package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "io"
    "net/http"
    "net/http/httptest"
    "net/url"
    "os"
    "path/filepath"
    "reflect"
    "strconv"
    "strings"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/autodl"
    commands "github.com/elebirds/loaf/internal/cli"
    application "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/credentials"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
)

type cloudTransport func(*http.Request) (*http.Response, error)

func (f cloudTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The platform control plane is simulated; native OpenSSH, askpass, rsync,
// bundled runner, durable execution and result download are real and isolated.
func TestCloudAcquireToDurableRunAndPull(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    for _, scenario := range []struct{ name, product, kind string }{
        {"standard-main", "standard", "main"}, {"standard-sub", "standard", "sub"},
        {"clone-main", "standard", "main"}, {"clone-sub", "standard", "sub"},
        {"pro-main", "pro", "main"}, {"pro-sub", "pro", "sub"}, {"pro-developer", "pro", ""},
    } {
        t.Run(scenario.name, func(t *testing.T) {
            product, kind := scenario.product, scenario.kind
            developer := kind == ""
            cloning := strings.HasPrefix(scenario.name, "clone-")
            password := product == "pro" || cloning
            f := newSSHFixture(t, password)
            if err := os.WriteFile(f.known, nil, 0600); err != nil {
                t.Fatal(err)
            }
            if password {
                // Prevent native SSH from choosing the fixture key: this case must
                // actually authenticate through the packaged askpass entry point.
                contents, err := os.ReadFile(f.config)
                if err != nil {
                    t.Fatal(err)
                }
                contents = bytes.ReplaceAll(contents, []byte(filepath.ToSlash(f.key)), []byte(filepath.ToSlash(filepath.Join(f.dir, "no-private-key"))))
                if err := os.WriteFile(f.config, contents, 0600); err != nil {
                    t.Fatal(err)
                }
            }
            project := t.TempDir()
            sourceFile(t, project, "loaf.toml", "[run]\n[outputs]\npaths = ['outputs']\n")
            sourceFile(t, project, "experiment.sh", "set -eu\ntest -z \"${LOAF_FIXTURE_TOKEN-}\"\ntest ! -d config/loaf\ntest ! -d state/loaf\nmkdir outputs\nprintf collected > outputs/result.txt\necho experiment-done\nexit 7\n")
            created, cloned, powerOff, restarted := 0, 0, 0, 0
            var deadline *time.Time
            customDisk := scenario.name == "standard-main" || scenario.name == "clone-main"
            observedIDs := []string{}
            factory := autodl.Factory{LookupEnv: func(name string) (string, bool) {
                if name != "LOAF_FIXTURE_TOKEN" {
                    t.Fatal(name)
                }
                return "mock-platform-token", true
            }, HTTP: &http.Client{Transport: cloudTransport(func(r *http.Request) (*http.Response, error) {
                host := "www.autodl.com"
                if developer {
                    host = "api.autodl.com"
                }
                if r.URL.Host != host {
                    t.Fatal("wrong credential destination", r.URL)
                }
                loginRequest := strings.HasSuffix(r.URL.Path, "/login") || strings.HasSuffix(r.URL.Path, "/new_login") || strings.HasSuffix(r.URL.Path, "/passport") || strings.HasSuffix(r.URL.Path, "/login_failed/count")
                if !loginRequest && r.Header.Get("Authorization") != "mock-platform-token" {
                    t.Fatal("missing authorization")
                }
                result := any(nil)
                switch {
                case strings.HasSuffix(r.URL.Path, "/login_failed/count"):
                    result = map[string]any{"sms_2fa": false, "pv": 0}
                case strings.HasSuffix(r.URL.Path, "/new_login"), strings.HasSuffix(r.URL.Path, "/sub_user/login"):
                    username, field := "13800000000", "username"
                    if kind == "sub" {
                        username, field = "student@master", "sub_name"
                    }
                    principal := map[string]any{"uuid": "principal-fixture", field: username}
                    if kind == "sub" {
                        principal["uuid"], principal["id"] = "", 123
                    }
                    result = map[string]any{"ticket": "fixture-ticket", "user": principal}
                case strings.HasSuffix(r.URL.Path, "/passport"):
                    result = map[string]string{"token": "mock-platform-token"}
                case r.URL.Path == "/api/v1/user/detail":
                    result = map[string]string{"uuid": "principal-fixture", "username": "13800000000"}
                case r.URL.Path == "/api/v1/sub_user":
                    result = map[string]any{"id": 123, "uuid": "parent-fixture", "sub_name": "student@master", "roles": map[string]bool{"instance": true, "instance_pro": true}}
                case strings.HasSuffix(r.URL.Path, "/machine_pro/gpu_type"):
                    result = []any{map[string]any{"gpu_type": "fixture-GPU", "gpu_idle_num": 1, "gpu_total_number": 1}}
                case strings.HasSuffix(r.URL.Path, "/machine_pro/gpu_spec_config"):
                    result = []any{map[string]any{"id": 21, "cpu_num_from": 8, "memory_size_from": 32 << 30}}
                case strings.HasSuffix(r.URL.Path, "/order/price/preview/pro"), strings.HasSuffix(r.URL.Path, "/order/price/preview"):
                    if customDisk {
                        var body map[string]any
                        if json.NewDecoder(r.Body).Decode(&body) != nil || body["expand_data_disk"] != float64(200<<30) {
                            t.Fatal("preview must charge only for paid space", body)
                        }
                    }
                    compute, disk := "instance", "data_disk"
                    if product == "pro" {
                        compute, disk = "instance_pro", "system_disk"
                    }
                    result = map[string]any{"discount_list": []any{map[string]any{"product_type": compute, "origin_price": 1000, "total_reduction": 0}, map[string]any{"product_type": disk, "origin_price": 0, "total_reduction": 0}}}
                case strings.HasSuffix(r.URL.Path, "/image/all"):
                    result = []any{map[string]any{
                        "label_name": "PyTorch",
                        "children": []any{map[string]any{
                            "label_name": "2.3.0",
                            "children": []any{map[string]any{
                                "label_name": "3.10",
                                "children":   []any{map[string]any{"label_name": map[string]any{"uuid": "image-fixture"}}},
                            }},
                        }},
                    }}
                case strings.HasSuffix(r.URL.Path, "/common"):
                    result = map[string]any{"region_list": []any{map[string]string{"region_sign": "west-D", "region_name": "West", "visible": "all", "used_for": "all"}}}
                case strings.HasSuffix(r.URL.Path, "/user/machine/list"):
                    machine := map[string]any{"machine_id": "machine-fixture", "gpu_name": "fixture-GPU", "gpu_idle_num": 1, "payg_price": 1000, "gpu_memory": 24 << 30, "cpu_per_gpu": 8, "mem_per_gpu": 32 << 30, "max_instance_disk_size": 100 << 30, "max_data_disk_expand_size": 500 << 30}
                    machine["region_sign"] = "west-D"
                    if cloning {
                        machine["chip_corp"] = "nvidia"
                        machine["cpu_arch"] = "x86"
                        machine["highest_cuda_version"] = "13.2"
                    }
                    result = map[string]any{"list": []any{machine}}
                case strings.HasSuffix(r.URL.Path, "/clone/payg"):
                    var body struct {
                        Source string         `json:"instance_uuid"`
                        Info   map[string]any `json:"instance_info"`
                    }
                    want := float64(150 << 30)
                    if customDisk {
                        want = float64(200 << 30)
                    }
                    if !cloning || json.NewDecoder(r.Body).Decode(&body) != nil || body.Source != "source-fixture" || body.Info["copy_data_disk_after_clone"] != true || body.Info["expand_data_disk"] != want {
                        t.Fatal("invalid system/data clone request")
                    }
                    created++
                    cloned++
                    result = "instance-fixture"
                case strings.HasSuffix(r.URL.Path, "/create/payg"), strings.HasSuffix(r.URL.Path, "/pro/create"):
                    if cloning {
                        t.Fatal("clone fell back to ordinary creation")
                    }
                    if customDisk {
                        var body map[string]map[string]any
                        if json.NewDecoder(r.Body).Decode(&body) != nil || body["instance_info"]["expand_data_disk"] != float64(200<<30) || body["price_info"]["expand_data_disk"] != float64(200<<30) {
                            t.Fatal("create and quote differ", body)
                        }
                    }
                    created++
                    result = "instance-fixture"
                case strings.HasSuffix(r.URL.Path, "/status"):
                    observedIDs = append(observedIDs, r.URL.Query().Get("instance_uuid"))
                    result = "running"
                case strings.HasSuffix(r.URL.Path, "/snapshot"):
                    observedIDs = append(observedIDs, r.URL.Query().Get("instance_uuid"))
                    result = map[string]any{"payg_price": 1000, "image": map[string]string{"image_type": "public"}}
                    if cloning {
                        result = map[string]any{"machine_info_snapshot": map[string]any{"max_instance_disk_size": 50 << 30}, "image": map[string]string{"image_type": "public", "image_name": "source-image", "chip_corp": "nvidia", "cpu_arch": "x86", "cuda_version": "12.8"}}
                    }
                    if developer {
                        result = map[string]any{"status": "running", "ssh_command": "ssh -p " + f.port + " researcher@127.0.0.1", "root_password": "loaf-fixture-password", "jupyter_token": "never-public"}
                    }
                case strings.HasSuffix(r.URL.Path, "/timed/shutdown"):
                    var body map[string]string
                    if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["instance_uuid"] != "instance-fixture" || deadline != nil {
                        t.Fatal("invalid run deadline request", body)
                    }
                    at, err := time.ParseInLocation("2006-01-02 15:04", body["shutdown_at"], time.FixedZone("CST", 8*3600))
                    if err != nil || time.Until(at) < 118*time.Minute || time.Until(at) > 2*time.Hour {
                        t.Fatal(at, err)
                    }
                    deadline = &at
                case strings.HasSuffix(r.URL.Path, "/restart"):
                    var body map[string]string
                    if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["instance_uuid"] != "instance-fixture" {
                        t.Fatal(body)
                    }
                    restarted++
                case strings.HasSuffix(r.URL.Path, "/power_off"):
                    var body map[string]string
                    if json.NewDecoder(r.Body).Decode(&body) != nil || body["instance_uuid"] != "instance-fixture" {
                        t.Fatal("power off used replacement alias", body)
                    }
                    powerOff++
                default:
                    row := map[string]any{"uuid": "instance-fixture", "status": "running", "ssh_command": "ssh -p " + f.port + " researcher@127.0.0.1", "root_password": "loaf-fixture-password"}
                    row["charge_type"] = "payg"
                    row["timed_shutdown_at"] = map[string]any{"Valid": deadline != nil, "Time": deadline}
                    rows := []any{row}
                    if cloning {
                        row["region_sign"] = "west-D"
                        row["additional_info"] = map[string]any{"copy_data_disk_after_clone_status": "Succeed"}
                        rows = append(rows, map[string]any{"uuid": "source-fixture", "status": "shutdown", "region_sign": "west-D", "expand_data_disk_size": int64(150) << 30})
                    }
                    result = map[string]any{"list": rows, "result_total": len(rows)}
                }
                data, _ := json.Marshal(map[string]any{"code": "Success", "data": result})
                return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}, nil
            })}}
            store := config.New(project, filepath.Join(project, "config"), filepath.Join(project, "state"))
            state := local.New(store.StateDir)
            auth := &cloud.Authentication{Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
            auth.Authenticate = factory.Login
            factory.ReadSession = auth.Read
            factory.SaveSession = auth.UpdateSession
            f.client.AskpassExecutable = os.Getenv("LOAF_BIN")
            f.client.SensitiveEnv = []string{"LOAF_FIXTURE_TOKEN"}
            t.Setenv("LOAF_FIXTURE_TOKEN", "mock-platform-token")
            f.client.Resolve = func(ctx context.Context, target config.Target) (config.Target, string, error) {
                b := target.Cloud
                p, err := factory.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
                if err != nil {
                    return config.Target{}, "", err
                }
                c, err := p.Connection(ctx, b.Ref)
                if err != nil {
                    return config.Target{}, "", err
                }
                observedIDs = append(observedIDs, b.Ref.ID)
                target.Cloud = nil
                target.Destination = c.User + "@" + c.Host
                target.Args = []string{"-F", f.config, "-p", strconv.Itoa(c.Port)}
                return target, c.Password, nil
            }
            bootstrap := execution.Bootstrap{Remote: f.client}
            prepare := func(ctx context.Context, target config.Target, arch string, batch bool) (string, error) {
                if arch == "" {
                    var err error
                    arch, err = f.client.RunnerArch(ctx, target, batch)
                    if err != nil {
                        return "", err
                    }
                }
                info, err := bootstrap.Verify(ctx, target, arch, batch)
                return info.Path, err
            }
            sender := ssh.Rsync{Client: f.client, Binary: f.client.RsyncBinary}
            runs := &execution.Service{Index: state, Observations: state, Check: integrationPreflight{f.client}, Runner: prepare, Send: sender, Remote: f.client}
            dependencies := application.Dependencies{Config: store, State: state, Auth: auth, Cloud: &cloud.Service{Open: factory.Open, Receipts: cloud.Receipts{Dir: filepath.Dir(state.Path)}}, Runs: runs, Checker: f.client, Runner: bootstrap, Operations: f.client, Puller: sources.PullService{Remote: f.client, Runner: prepare, Receive: sender}, CWD: project}
            o := commands.Options{Env: map[string]string{"LANG": "C"}, In: strings.NewReader("")}
            execute := func(args []string) int {
                settings, err := store.Load()
                invocation := dependencies
                o.App = application.New(invocation, settings)
                o.Language, o.InitError = settings.Language, err
                return commands.Execute(context.Background(), args, o)
            }
            invoke := func(args ...string) []byte {
                t.Helper()
                var out, diagnostic bytes.Buffer
                o.Out, o.Err = &out, &diagnostic
                code := execute(append(args, "--json"))
                if code != 0 || diagnostic.Len() != 0 {
                    t.Fatalf("%v: %d %s %s", args, code, out.String(), diagnostic.String())
                }
                if strings.Contains(out.String(), "loaf-fixture-password") || strings.Contains(out.String(), "mock-platform-token") || strings.Contains(out.String(), "never-public") {
                    t.Fatal("public output exposed a secret")
                }
                return out.Bytes()
            }
            if developer {
                invoke("cloud", "account", "add", "demo", "--product", "pro", "--auth", "developer", "--token-env", "LOAF_FIXTURE_TOKEN", "--default")
            } else {
                username := "13800000000"
                if kind == "sub" {
                    username = "student@master"
                }
                o.In = strings.NewReader("fixture-login-password\n")
                invoke("cloud", "login", "demo", "--username", username, "--password-stdin", "--credential-store", "file", "--default", "--product", product)
                o.In = strings.NewReader("")
            }
            acquire := []string{"cloud", "acquire", "gpu", "--image", "image-fixture", "--ready-timeout", "0s", "--yes"}
            if cloning {
                acquire = []string{"cloud", "acquire", "gpu", "--clone-from", "source-fixture", "--max-compute-hourly-price", "3.00", "--wait", "0s", "--ready-timeout", "0s", "--yes"}
            }
            if product == "pro" {
                acquire = append(acquire, "--cuda-from", "118")
                if developer {
                    acquire = append(acquire, "--gpu-spec", "spec-fixture", "--allow-unquoted")
                } else {
                    acquire = append(acquire, "--gpu-spec-id", "21", "--max-compute-hourly-price", "3.00")
                }
            }
            if customDisk {
                acquire = append(acquire, "--data-disk", "300GB", "--max-storage-daily-price", "2.00")
            }
            invoke(acquire...)
            if created != 1 || cloning && cloned != 1 {
                t.Fatal(created)
            }
            if known, err := os.ReadFile(f.known); err != nil || len(known) == 0 {
                t.Fatal("JSON acquisition did not establish first-use provider trust", err)
            }
            if listed := invoke("machine", "list"); !strings.Contains(string(listed), `"name":"gpu"`) || !strings.Contains(string(listed), `"id":"instance-fixture"`) {
                t.Fatal("acquired machine binding missing", string(listed))
            }
            invoke("machine", "use", "gpu")
            var started struct{ Data execution.View }
            // Flags must precede --; the experiment argv must be preserved literally.
            var out, diagnostic bytes.Buffer
            o.Out, o.Err = &out, &diagnostic
            runArgs := []string{"run", "--wait", "--json"}
            if scenario.name == "standard-main" {
                runArgs = append(runArgs, "--shutdown-after", "2h")
            }
            code := execute(append(runArgs, "--", "/bin/sh", "experiment.sh"))
            if code != 0 || json.Unmarshal(out.Bytes(), &started) != nil || started.Data.Status != "failed" || started.Data.ExitCode == nil || *started.Data.ExitCode != 7 {
                t.Fatal(code, out.String(), diagnostic.String())
            }
            if scenario.name == "standard-main" {
                if deadline == nil || started.Data.Shutdown == nil || !deadline.Equal(*started.Data.Shutdown.At) {
                    t.Fatal(out.String())
                }
                invoke("cloud", "restart", "gpu", "-y")
                if restarted != 1 || powerOff != 0 {
                    t.Fatal(restarted, powerOff)
                }
            }
            // Replace the alias after submission; saved run operations must still
            // refresh the original instance ID, not the new alias's resource.
            cfg, err := store.Load()
            if err != nil {
                t.Fatal(err)
            }
            changed := cfg.Targets["gpu"]
            copy := *changed.Cloud
            copy.Ref.ID = "another-instance"
            changed.Cloud = &copy
            if err := store.Add(context.Background(), "gpu", changed, true); err != nil {
                t.Fatal(err)
            }
            observedIDs = nil
            var details struct{ Data execution.LocalDetails }
            raw := invoke("status", started.Data.ID, "--local")
            if json.Unmarshal(raw, &details) != nil || details.Data.Instance == nil || details.Data.Instance.ID != "instance-fixture" || details.Data.CurrentInstance == nil || details.Data.CurrentInstance.ID != "another-instance" || len(observedIDs) != 0 {
                t.Fatal("offline inspection did not distinguish the original and current instances", string(raw))
            }
            invoke("logs", started.Data.ID)
            var pulled struct{ Data sources.PullResult }
            if err := json.Unmarshal(invoke("pull", started.Data.ID), &pulled); err != nil {
                t.Fatal(err)
            }
            contents, err := os.ReadFile(filepath.Join(pulled.Data.Destination, "outputs", "result.txt"))
            if err != nil || string(contents) != "collected" {
                t.Fatal(string(contents), err)
            }
            for _, id := range observedIDs {
                if id != "instance-fixture" {
                    t.Fatal("saved run redirected", observedIDs)
                }
            }
            if len(observedIDs) == 0 {
                t.Fatal("no connection refresh observed")
            }
            root, _, err := config.Discover(context.Background(), project)
            if err != nil {
                t.Fatal(err)
            }
            projectRecord, err := state.Existing(root)
            if err != nil {
                t.Fatal(err)
            }
            records, err := state.Runs(projectRecord.ID)
            if err != nil || len(records) != 1 || records[0].Connection.Cloud.Ref.ID != "instance-fixture" {
                t.Fatal(records, err)
            }
            invoke("cloud", "credentials", "instance-fixture")
            if scenario.name == "standard-main" || scenario.name == "pro-main" {
                for _, op := range []string{"start", "stop"} {
                    var response struct{ Data cloud.Receipt }
                    raw := invoke("cloud", op, "--run", started.Data.ID, "--yes")
                    if json.Unmarshal(raw, &response) != nil || response.Data.RunID != started.Data.ID || response.Data.Instance == nil || response.Data.Instance.ID != "instance-fixture" {
                        t.Fatal("run power lost original instance", string(raw))
                    }
                }
            } else {
                invoke("cloud", "stop", "instance-fixture", "--yes")
            }
            if powerOff != 1 || created != 1 {
                t.Fatal(powerOff, created)
            }
            data, err := os.ReadFile(store.ConfigFile)
            if err != nil || bytes.Contains(data, []byte("loaf-fixture-password")) || bytes.Contains(data, []byte("mock-platform-token")) || bytes.Contains(data, []byte("fixture-login-password")) {
                t.Fatal("secret persisted", err)
            }
            // A changed key still fails, even with provider credentials.
            known, err := os.ReadFile(f.known)
            if err != nil {
                t.Fatal(err)
            }
            wrongKey, err := os.ReadFile(f.key + ".pub")
            if err != nil {
                t.Fatal(err)
            }
            changedKey := []byte("[127.0.0.1]:" + f.port + " " + strings.TrimSpace(string(wrongKey)) + "\n")
            if err := os.WriteFile(f.known, changedKey, 0600); err != nil {
                t.Fatal(err)
            }
            t.Cleanup(func() { _ = os.WriteFile(f.known, known, 0600) })
            original := records[0].Connection
            if _, err := f.client.Execute(context.Background(), original, "true", nil, true); err == nil {
                t.Fatal("provider connection accepted a changed host key")
            }
            if retained, err := os.ReadFile(f.known); err != nil || !bytes.Equal(retained, changedKey) {
                t.Fatal("changed key was overwritten", err)
            }
            if created != 1 {
                t.Fatal("connection failure rented a replacement")
            }
        })
    }
}

type integrationPreflight struct{ client *ssh.Client }

func (p integrationPreflight) Check(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, error) {
    return p.client.Preflight(ctx, target, dir, batch)
}

type redirectTransport struct {
    target *url.URL
    base   http.RoundTripper
    t      *testing.T
}

func (rt redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
    if req.URL.Host != "www.autodl.com" {
        rt.t.Fatalf("unexpected AutoDL host: %s", req.URL.String())
    }
    clone := req.Clone(req.Context())
    clone.URL.Scheme = rt.target.Scheme
    clone.URL.Host = rt.target.Host
    clone.Host = rt.target.Host
    return rt.base.RoundTrip(clone)
}

func TestCloudAutoDLPoolCloneReplaceReleaseAndNoGPUStart(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newSSHFixture(t, true)
    if err := os.WriteFile(f.known, nil, 0600); err != nil {
        t.Fatal(err)
    }
    // Force password auth through the packaged askpass entry point.
    cfgBytes, err := os.ReadFile(f.config)
    if err != nil {
        t.Fatal(err)
    }
    cfgBytes = bytes.ReplaceAll(cfgBytes, []byte(filepath.ToSlash(f.key)), []byte(filepath.ToSlash(filepath.Join(f.dir, "no-private-key"))))
    if err := os.WriteFile(f.config, cfgBytes, 0600); err != nil {
        t.Fatal(err)
    }

    var mu sync.Mutex
    createdMachine := ""
    clonedSource := ""
    powerOnPayloads := []map[string]any{}
    releasedIDs := []string{}
    statuses := map[string]string{}

    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        mu.Lock()
        defer mu.Unlock()
        writeOK := func(data any) {
            w.Header().Set("Content-Type", "application/json")
            _ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
        }
        switch {
        case strings.HasSuffix(r.URL.Path, "/login_failed/count"):
            writeOK(map[string]any{"sms_2fa": false, "pv": 0})
        case strings.HasSuffix(r.URL.Path, "/new_login"):
            writeOK(map[string]any{"ticket": "ticket-v1", "user": map[string]any{"uuid": "principal-v1", "username": "13800000000"}})
        case strings.HasSuffix(r.URL.Path, "/passport"):
            writeOK(map[string]string{"token": "mock-v1-token"})
        case r.URL.Path == "/api/v1/user/detail":
            writeOK(map[string]string{"uuid": "principal-v1", "username": "13800000000"})
        case strings.HasSuffix(r.URL.Path, "/common"):
            writeOK(map[string]any{"region_list": []any{map[string]string{"region_sign": "west-D", "region_name": "West", "visible": "all", "used_for": "all"}}})
        case strings.HasSuffix(r.URL.Path, "/user/machine/list"):
            // RTX 4090D is cheaper (1.50/hr) than RTX 4090 (2.40/hr); --pool tier order must still pick RTX 4090 first.
            writeOK(map[string]any{"list": []any{
                map[string]any{
                    "machine_id": "m-4090d", "gpu_name": "RTX 4090D", "gpu_idle_num": 1, "payg_price": 1500,
                    "gpu_memory": 24 << 30, "cpu_per_gpu": 8, "mem_per_gpu": 32 << 30, "max_instance_disk_size": 100 << 30,
                    "chip_corp": "nvidia", "cpu_arch": "x86", "highest_cuda_version": "13.2", "region_sign": "west-D", "max_data_disk_expand_size": 500 << 30,
                },
                map[string]any{
                    "machine_id": "m-4090", "gpu_name": "RTX 4090", "gpu_idle_num": 1, "payg_price": 2400,
                    "gpu_memory": 24 << 30, "cpu_per_gpu": 8, "mem_per_gpu": 32 << 30, "max_instance_disk_size": 100 << 30,
                    "chip_corp": "nvidia", "cpu_arch": "x86", "highest_cuda_version": "13.2", "region_sign": "west-D", "max_data_disk_expand_size": 500 << 30,
                },
            }})
        case strings.HasSuffix(r.URL.Path, "/order/price/preview"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            price := 2400
            if body["machine_id"] == "m-4090d" {
                price = 1500
            }
            writeOK(map[string]any{"discount_list": []any{
                map[string]any{"product_type": "instance", "origin_price": price, "total_reduction": 0},
                map[string]any{"product_type": "data_disk", "origin_price": 0, "total_reduction": 0},
            }})
        case strings.HasSuffix(r.URL.Path, "/create/payg"):
            var body struct {
                Info map[string]any `json:"instance_info"`
            }
            _ = json.NewDecoder(r.Body).Decode(&body)
            createdMachine, _ = body.Info["machine_id"].(string)
            statuses["inst-pool-1"] = "running"
            writeOK("inst-pool-1")
        case strings.HasSuffix(r.URL.Path, "/clone/payg"):
            var body struct {
                Source string         `json:"instance_uuid"`
                Info   map[string]any `json:"instance_info"`
            }
            _ = json.NewDecoder(r.Body).Decode(&body)
            clonedSource = body.Source
            statuses["inst-clone-2"] = "running"
            writeOK("inst-clone-2")
        case strings.HasSuffix(r.URL.Path, "/power_off"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            if id, ok := body["instance_uuid"].(string); ok {
                statuses[id] = "shutdown"
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/power_on"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            powerOnPayloads = append(powerOnPayloads, body)
            if id, ok := body["instance_uuid"].(string); ok {
                statuses[id] = "running"
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/release"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            if id, ok := body["instance_uuid"].(string); ok {
                releasedIDs = append(releasedIDs, id)
                delete(statuses, id)
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/status"):
            id := r.URL.Query().Get("instance_uuid")
            st := statuses[id]
            if st == "" {
                st = "running"
            }
            writeOK(st)
        case strings.HasSuffix(r.URL.Path, "/image/all"):
            writeOK([]any{map[string]any{
                "label_name": "PyTorch",
                "children": []any{map[string]any{
                    "label_name": "2.8",
                    "children": []any{map[string]any{
                        "label_name": "3.12",
                        "children": []any{map[string]any{
                            "label_name": map[string]any{"uuid": "image-fixture", "v": "12.8", "chip_corp": "nvidia", "cpu_arch": "x86"},
                        }},
                    }},
                }},
            }})
        case strings.HasSuffix(r.URL.Path, "/snapshot"):
            writeOK(map[string]any{"image": map[string]string{
                "image_type": "public", "image_name": "image-fixture",
                "chip_corp": "nvidia", "cpu_arch": "x86", "cuda_version": "12.8",
            }})
        default:
            rows := []any{}
            for id, st := range statuses {
                row := map[string]any{
                    "uuid": id, "status": st,
                    "ssh_command": "ssh -p " + f.port + " researcher@127.0.0.1", "root_password": "loaf-fixture-password",
                    "region_sign": "west-D", "snapshot_gpu_alias_name": "RTX 4090", "req_gpu_amount": 1,
                    "expand_data_disk_size": int64(0),
                }
                if id == "inst-clone-2" {
                    row["additional_info"] = map[string]any{"copy_data_disk_after_clone_status": "Succeed"}
                }
                rows = append(rows, row)
            }
            writeOK(map[string]any{"list": rows, "result_total": len(rows)})
        }
    }))
    defer server.Close()

    serverURL, err := url.Parse(server.URL)
    if err != nil {
        t.Fatal(err)
    }
    project := t.TempDir()
    store := config.New(project, filepath.Join(project, "config"), filepath.Join(project, "state"))
    state := local.New(store.StateDir)
    t.Cleanup(func() { _ = state.Close() })
    auth := &cloud.Authentication{Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
    factory := autodl.Factory{
        HTTP: &http.Client{Transport: redirectTransport{target: serverURL, base: server.Client().Transport, t: t}},
    }
    auth.Authenticate = factory.Login
    factory.ReadSession = auth.Read
    factory.SaveSession = auth.UpdateSession

    f.client.AskpassExecutable = os.Getenv("LOAF_BIN")
    f.client.Resolve = func(ctx context.Context, target config.Target) (config.Target, string, error) {
        b := target.Cloud
        p, err := factory.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
        if err != nil {
            return config.Target{}, "", err
        }
        c, err := p.Connection(ctx, b.Ref)
        if err != nil {
            return config.Target{}, "", err
        }
        target.Cloud = nil
        target.Destination = c.User + "@" + c.Host
        target.Args = []string{"-F", f.config, "-p", strconv.Itoa(c.Port)}
        return target, c.Password, nil
    }

    deps := application.Dependencies{
        Config:     store,
        State:      state,
        Auth:       auth,
        Cloud:      &cloud.Service{Open: factory.Open, Receipts: cloud.Receipts{Dir: filepath.Dir(state.Path)}},
        Checker:    f.client,
        Operations: f.client,
        CWD:        project,
    }
    opts := commands.Options{Env: map[string]string{"LANG": "C"}, In: strings.NewReader("")}
    invoke := func(args ...string) []byte {
        t.Helper()
        settings, err := store.Load()
        opts.App = application.New(deps, settings)
        opts.Language, opts.InitError = settings.Language, err
        var out, diagnostic bytes.Buffer
        opts.Out, opts.Err = &out, &diagnostic
        code := commands.Execute(context.Background(), append(args, "--json"), opts)
        if code != 0 || diagnostic.Len() != 0 {
            t.Fatalf("%v: exit=%d out=%s err=%s", args, code, out.String(), diagnostic.String())
        }
        return out.Bytes()
    }

    opts.In = strings.NewReader("fixture-login-password\n")
    invoke("cloud", "login", "demo", "--username", "13800000000", "--password-stdin", "--credential-store", "file", "--default", "--product", "standard")
    opts.In = strings.NewReader("")

    // 1. --pool selects highest priority matching tier (RTX 4090 over cheaper RTX 4090D).
    invoke("cloud", "acquire", "gpu", "--pool", "RTX 4090<=2.6,RTX 4090D<=2.2", "--image", "image-fixture", "--ready-timeout", "0s", "-y")
    mu.Lock()
    gotMachine := createdMachine
    mu.Unlock()
    if gotMachine != "m-4090" {
        t.Fatalf("--pool did not honor tier priority: created machine=%q, want m-4090", gotMachine)
    }

    // 2. Stop and restart in --no-gpu mode (verifies payload:"non_gpu").
    invoke("cloud", "stop", "gpu", "-y")
    invoke("cloud", "start", "gpu", "--no-gpu", "-y")
    mu.Lock()
    gotPowerOn := append([]map[string]any(nil), powerOnPayloads...)
    mu.Unlock()
    if len(gotPowerOn) != 1 || gotPowerOn[0]["instance_uuid"] != "inst-pool-1" || gotPowerOn[0]["payload"] != "non_gpu" {
        t.Fatalf("cloud start --no-gpu sent wrong payload: %+v", gotPowerOn)
    }

    // 3. Stop, then clone with --clone-from gpu --replace --release-source.
    invoke("cloud", "stop", "gpu", "-y")
    invoke("cloud", "acquire", "gpu", "--clone-from", "gpu", "--replace", "--release-source", "--max-compute-hourly-price", "3.00", "--wait", "0s", "--ready-timeout", "0s", "-y")
    mu.Lock()
    gotCloneSrc := clonedSource
    gotReleased := append([]string(nil), releasedIDs...)
    mu.Unlock()
    if gotCloneSrc != "inst-pool-1" {
        t.Fatalf("clone source mismatch: %q", gotCloneSrc)
    }
    if !reflect.DeepEqual(gotReleased, []string{"inst-pool-1"}) {
        t.Fatalf("--release-source did not release original source: %v", gotReleased)
    }
    cfg, err := store.Load()
    if err != nil || cfg.Targets["gpu"].Cloud == nil || cfg.Targets["gpu"].Cloud.Ref.ID != "inst-clone-2" {
        t.Fatalf("--replace did not rebind gpu alias to cloned instance: %+v %v", cfg.Targets["gpu"], err)
    }

    // 4. cloud release -y releases the new cloned instance.
    invoke("cloud", "release", "gpu", "-y")
    mu.Lock()
    gotReleased = append([]string(nil), releasedIDs...)
    mu.Unlock()
    if !reflect.DeepEqual(gotReleased, []string{"inst-pool-1", "inst-clone-2"}) {
        t.Fatalf("cloud release -y did not release cloned instance: %v", gotReleased)
    }
}
