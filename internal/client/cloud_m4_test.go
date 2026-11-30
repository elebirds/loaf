package client

import (
    "context"
    "encoding/json"
    "errors"
    "io"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "runtime"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type m4MockProvider struct {
    source       cloud.CloneSource
    offers       []cloud.Offer
    catalogItems []cloud.CatalogItem
    searchPlan   cloud.Plan
    clonePlan    cloud.Plan
    cloneRef     cloud.Ref
    cloneCount   int
    getStatus    func(poll int, ref cloud.Ref) (cloud.Instance, error)
    getPolls     int
    startNoGPU   int
    startErr     error
    stopped      []cloud.Ref
    released     []cloud.Ref
    releaseErr   error
}

func (p *m4MockProvider) List(context.Context, int) (cloud.Page, error) { return cloud.Page{}, nil }
func (p *m4MockProvider) Get(_ context.Context, r cloud.Ref) (cloud.Instance, error) {
    p.getPolls++
    if p.getStatus != nil {
        return p.getStatus(p.getPolls, r)
    }
    return cloud.Instance{Ref: r, Status: "running", Region: p.source.Region, CloneDataStatus: "succeeded"}, nil
}
func (p *m4MockProvider) Connection(context.Context, cloud.Ref) (cloud.Connection, error) {
    return cloud.Connection{Host: "gpu.example.com", Port: 22, User: "root"}, nil
}
func (p *m4MockProvider) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    return cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "created-1"}, nil
}
func (p *m4MockProvider) Start(context.Context, cloud.Ref) error { return p.startErr }
func (p *m4MockProvider) StartWithOptions(_ context.Context, _ cloud.Ref, opts cloud.StartOptions) error {
    if opts.NoGPU {
        p.startNoGPU++
    }
    return p.startErr
}
func (p *m4MockProvider) Stop(_ context.Context, r cloud.Ref) error {
    p.stopped = append(p.stopped, r)
    return nil
}
func (p *m4MockProvider) Release(_ context.Context, r cloud.Ref) error {
    p.released = append(p.released, r)
    return p.releaseErr
}
func (p *m4MockProvider) Search(_ context.Context, plan cloud.Plan, _, _ int) (cloud.InventoryPage, error) {
    p.searchPlan = plan
    return cloud.InventoryPage{Offers: p.offers, Examined: len(p.offers), Complete: true}, nil
}
func (p *m4MockProvider) Catalog(_ context.Context, _ cloud.CatalogInput) (cloud.CatalogPage, error) {
    return cloud.CatalogPage{Items: p.catalogItems, Examined: len(p.catalogItems), Complete: true}, nil
}
func (p *m4MockProvider) CloneSource(_ context.Context, r cloud.Ref) (cloud.CloneSource, error) {
    s := p.source
    s.Instance = r
    return s, nil
}
func (p *m4MockProvider) Clone(_ context.Context, plan cloud.Plan, _ *cloud.Offer) (cloud.Ref, error) {
    p.cloneCount++
    p.clonePlan = plan
    if p.cloneRef.ID != "" {
        return p.cloneRef, nil
    }
    return cloud.Ref{Provider: "autodl", Product: "standard", Account: plan.Clone.Instance.Account, ID: "new-clone"}, nil
}

type m4MockOps struct {
    stdout       string
    err          error
    lastIn       ssh.ExecInput
    calls        int
    authorizeKey func(context.Context, config.Target, ssh.ExecInput, io.Reader) error
}

func (o *m4MockOps) Exec(ctx context.Context, target config.Target, in ssh.ExecInput, stdin io.Reader, stdout, _ io.Writer) (ssh.ExecResult, error) {
    o.calls++
    o.lastIn = in
    if stdin != nil && o.authorizeKey != nil {
        if err := o.authorizeKey(ctx, target, in, stdin); err != nil {
            return ssh.ExecResult{Status: "failed"}, err
        }
    }
    if o.stdout != "" && stdout != nil {
        _, _ = io.WriteString(stdout, o.stdout)
    }
    if o.err != nil {
        return ssh.ExecResult{Status: "unconfirmed"}, o.err
    }
    zero := 0
    return ssh.ExecResult{Status: "succeeded", ExitCode: &zero}, nil
}
func (o *m4MockOps) Interactive(context.Context, config.Target, io.Reader, io.Writer, io.Writer) error {
    return nil
}
func (o *m4MockOps) Forward(context.Context, config.Target, int, int, bool, io.Writer) error {
    return nil
}

func m4ResourcesFixture(t *testing.T, p *m4MockProvider, ops *m4MockOps) (*Resources, cloud.Account, cloud.Binding) {
    t.Helper()
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    root := t.TempDir()
    store := config.New(root, filepath.Join(root, "cfg"), filepath.Join(root, "state"))
    acc := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential:     cloud.CredentialRef{Mode: "session", Env: "TEST_TOKEN"},
    }
    if err := store.AddCloudAccount(context.Background(), "demo", acc, true, true); err != nil {
        t.Fatal(err)
    }
    oldBinding := cloud.Binding{
        Ref:      cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "old-src"},
        Settings: acc,
    }
    if err := store.Add(context.Background(), "gpu", config.Target{Cloud: &oldBinding, RemoteBase: DefaultRemoteBase}, true); err != nil {
        t.Fatal(err)
    }
    settings, err := store.Load()
    if err != nil {
        t.Fatal(err)
    }
    r := &Resources{
        Config:     store,
        Settings:   settings,
        Operations: ops,
        CWD:        t.TempDir(),
        HomeDir:    home,
        ReadyWait:  func(context.Context, time.Duration) error { return nil },
        Cloud: &cloud.Service{
            Open:     func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil },
            Receipts: cloud.Receipts{Dir: filepath.Join(root, "receipts")},
            Wait:     func(context.Context, time.Duration) error { return nil },
        },
    }
    return r, acc, oldBinding
}

func TestCloudAcquireInPlaceCloneInheritsGPUSpecReplacesAndReleasesSource(t *testing.T) {
    yes := true
    p := &m4MockProvider{
        source: cloud.CloneSource{
            Region: "west-D", Image: "base-img", Vendor: "nvidia", Architecture: "x86", CUDA: "12.4",
            GPUModel: "RTX 4090", GPUCount: 2, ExpandDataDiskGB: 50,
        },
        offers: []cloud.Offer{
            {ID: "m-other", Model: "RTX 3090", Vendor: "nvidia", Region: "west-D", GPUCount: 2, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "1.50", Currency: "CNY"}},
            {ID: "m-4090", Model: "RTX 4090", Vendor: "nvidia", Region: "west-D", GPUCount: 2, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "4.80", Currency: "CNY"}},
        },
    }
    ops := &m4MockOps{stdout: autoDLTmpMarker + "\n"}
    r, _, oldBinding := m4ResourcesFixture(t, p, ops)

    // Without --replace, targeting existing alias "gpu" fails.
    cloneFrom := "gpu"
    _, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name: "gpu", CloneFrom: &cloneFrom, Yes: true, Limit: 100, ReadyTimeout: 30 * time.Minute,
    }, nil, nil)
    if err == nil {
        t.Fatal("expected target_exists without Replace")
    }

    // --release-source without --clone-from is rejected.
    _, err = r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name: "fresh", ReleaseSource: true, Yes: true, Limit: 100,
    }, nil, nil)
    if err == nil {
        t.Fatal("expected error for ReleaseSource without CloneFrom")
    }

    // In-place revive: --clone-from gpu --replace --release-source inherits RTX 4090 x2,
    // auto-detects /root/autodl-tmp, updates alias "gpu", and releases old-src.
    events := []string{}
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:          "gpu",
        CloneFrom:     &cloneFrom,
        Replace:       true,
        ReleaseSource: true,
        Yes:           true,
        Limit:         100,
        ReadyTimeout:  45 * time.Minute,
    }, nil, func(e cloud.Event) error {
        events = append(events, e.Type)
        return nil
    })
    if err != nil {
        t.Fatal(err)
    }
    if !reflect.DeepEqual(p.clonePlan.Requirements.GPUModels, []string{"RTX 4090"}) || p.clonePlan.Requirements.GPUCount != 2 {
        t.Fatalf("failed to inherit source GPU spec: %+v", p.clonePlan.Requirements)
    }
    if res.Binding == nil || res.Binding.Status != "ready" || res.Binding.Instance.ID != "new-clone" || res.Binding.RemoteBase != AutoDLRemoteBase {
        t.Fatalf("unexpected binding: %+v", res.Binding)
    }
    if res.SourceRelease == nil || res.SourceRelease.Status != "completed" || !reflect.DeepEqual(p.released, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("expected old source released once: rel=%+v released=%v", res.SourceRelease, p.released)
    }
    savedCfg, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    if savedCfg.Targets["gpu"].Cloud.Ref.ID != "new-clone" || savedCfg.Targets["gpu"].RemoteBase != AutoDLRemoteBase {
        t.Fatalf("config target not updated in place: %+v", savedCfg.Targets["gpu"])
    }
    if _, err := os.Stat(filepath.Join(r.HomeDir, ".ssh")); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("replacement created an SSH export the user did not opt into", err)
    }
    sawReleasedEvent := false
    for _, ev := range events {
        if ev == "source_released" {
            sawReleasedEvent = true
        }
    }
    if !sawReleasedEvent {
        t.Fatalf("expected source_released event, got %v", events)
    }
}

func TestCloudCloneOverridesGPUSpecAndSupportsLongCopyAndStallDetection(t *testing.T) {
    yes := true
    p := &m4MockProvider{
        source: cloud.CloneSource{
            Region: "west-D", Image: "base-img", Vendor: "nvidia", Architecture: "x86", CUDA: "12.4",
            GPUModel: "RTX 4090", GPUCount: 2, ExpandDataDiskGB: 50,
        },
        offers: []cloud.Offer{
            {ID: "m-4090d", Model: "RTX 4090D", Vendor: "nvidia", Region: "west-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "2.10", Currency: "CNY"}},
        },
    }
    // Simulate 150 polls (150 * 5s = 12.5m > old 10m cap) in "copying", then "succeeded".
    p.getStatus = func(poll int, ref cloud.Ref) (cloud.Instance, error) {
        status := "copying"
        if poll > 150 {
            status = "succeeded"
        }
        return cloud.Instance{Ref: ref, Status: "running", Region: "west-D", CloneDataStatus: status}, nil
    }
    ops := &m4MockOps{}
    r, _, _ := m4ResourcesFixture(t, p, ops)
    cloneFrom := "gpu"
    count := 1

    // Preview accepts 2h for clones and rejects >2h; non-clone rejects >10m.
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "clone-long", CloneFrom: &cloneFrom, Limit: 100, ReadyTimeout: 2 * time.Hour,
    }); err != nil {
        t.Fatalf("clone preview rejected 2h timeout: %v", err)
    }
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "clone-too-long", CloneFrom: &cloneFrom, Limit: 100, ReadyTimeout: 2*time.Hour + time.Minute,
    }); err == nil {
        t.Fatal("clone preview accepted >2h timeout")
    }
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "plain-too-long", Limit: 100, ReadyTimeout: 15 * time.Minute,
    }); err == nil {
        t.Fatal("non-clone preview accepted >10m timeout")
    }

    // Override GPU model (via Pool) and count, and succeed after 12.5m of copying.
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:         "clone-copy",
        CloneFrom:    &cloneFrom,
        Plan:         CloudPlanInput{Explicit: cloud.Profile{Pool: []string{"RTX 4090D<=2.2"}, GPUCount: &count}},
        Yes:          true,
        Limit:        100,
        ReadyTimeout: 45 * time.Minute,
    }, nil, nil)
    if err != nil {
        t.Fatalf("expected clone >10m copy to succeed, got %v", err)
    }
    if p.getPolls != 151 || res.Binding.Status != "ready" || res.Binding.RemoteBase != DefaultRemoteBase {
        t.Fatalf("unexpected polls/binding: polls=%d binding=%+v", p.getPolls, res.Binding)
    }

    // Stall detection: instance stopped while copying fails after 3 polls without releasing source.
    p2 := &m4MockProvider{
        source: p.source,
        offers: p.offers,
        getStatus: func(_ int, ref cloud.Ref) (cloud.Instance, error) {
            return cloud.Instance{Ref: ref, Status: "stopped", Region: "west-D", CloneDataStatus: "copying"}, nil
        },
    }
    r2, _, _ := m4ResourcesFixture(t, p2, &m4MockOps{})
    _, err = r2.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:          "clone-stall",
        CloneFrom:     &cloneFrom,
        Plan:          CloudPlanInput{Explicit: cloud.Profile{Pool: []string{"RTX 4090D<=2.2"}, GPUCount: &count}},
        ReleaseSource: true,
        Yes:           true,
        Limit:         100,
        ReadyTimeout:  45 * time.Minute,
    }, nil, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLOUD_NOT_READY" || p2.getPolls != cloneStoppedStallPolls || len(p2.released) != 0 {
        t.Fatalf("expected fast stall failure without releasing source: err=%v polls=%d released=%v", err, p2.getPolls, p2.released)
    }
}

func TestCloudBindAutoDLTmpAutoDetectAndExplicitOverride(t *testing.T) {
    t.Run("detects_writable_autodl_tmp", func(t *testing.T) {
        p := &m4MockProvider{}
        ops := &m4MockOps{stdout: "noise line\n" + autoDLTmpMarker + "\n"}
        r, _, _ := m4ResourcesFixture(t, p, ops)
        bound, err := r.CloudBind(context.Background(), CloudBindInput{
            Name: "auto", Instance: "inst-auto", ReadyTimeout: time.Minute,
        })
        if err != nil || bound.Status != "ready" || bound.RemoteBase != AutoDLRemoteBase {
            t.Fatalf("expected %s, got bound=%+v err=%v", AutoDLRemoteBase, bound, err)
        }
        cfg, _ := r.Config.Load()
        if cfg.Targets["auto"].RemoteBase != AutoDLRemoteBase {
            t.Fatalf("config not saved with %s: %+v", AutoDLRemoteBase, cfg.Targets["auto"])
        }
    })

    t.Run("falls_back_when_absent", func(t *testing.T) {
        p := &m4MockProvider{}
        ops := &m4MockOps{stdout: ""}
        r, _, _ := m4ResourcesFixture(t, p, ops)
        bound, err := r.CloudBind(context.Background(), CloudBindInput{
            Name: "fallback", Instance: "inst-fallback", ReadyTimeout: time.Minute,
        })
        if err != nil || bound.Status != "ready" || bound.RemoteBase != DefaultRemoteBase {
            t.Fatalf("expected %s fallback, got bound=%+v err=%v", DefaultRemoteBase, bound, err)
        }
    })

    t.Run("preserves_explicit_remote_base", func(t *testing.T) {
        p := &m4MockProvider{}
        ops := &m4MockOps{stdout: autoDLTmpMarker + "\n"}
        r, _, _ := m4ResourcesFixture(t, p, ops)
        custom := "~/my-custom-projects"
        bound, err := r.CloudBind(context.Background(), CloudBindInput{
            Name: "custom", Instance: "inst-custom", RemoteBase: &custom, ReadyTimeout: time.Minute,
        })
        if err != nil || bound.Status != "ready" || bound.RemoteBase != custom {
            t.Fatalf("expected explicit %s preserved, got bound=%+v err=%v", custom, bound, err)
        }
        if !reflect.DeepEqual(ops.lastIn.Args, []string{"/bin/true"}) {
            t.Fatalf("explicit remote base should use /bin/true probe, got %v", ops.lastIn.Args)
        }
    })
}

func writeTestPublicKey(t *testing.T, home, name, content string) {
    t.Helper()
    dir := filepath.Join(home, ".ssh")
    if err := os.MkdirAll(dir, 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
        t.Fatal(err)
    }
}

func TestCloudBindAuthorizesDefaultSSHKey(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("exercise the command in a POSIX remote shell")
    }
    const key = `ssh-ed25519 AAAAfixture comment "$HOME" \ [.*] $(printf text) `
    const prior = "ssh-rsa AAAAprior existing key"
    for _, tc := range []struct{ name, existing string }{
        {"creates_remote_files", ""},
        {"preserves_unterminated_key", prior},
    } {
        t.Run(tc.name, func(t *testing.T) {
            ops := &m4MockOps{}
            r, _, _ := m4ResourcesFixture(t, &m4MockProvider{}, ops)
            writeTestPublicKey(t, r.HomeDir, "id_ed25519.pub", key+"\n")
            writeTestPublicKey(t, r.HomeDir, "id_ecdsa.pub", "ecdsa-sha2-nistp256 AAAAfallback\n")
            remoteHome := t.TempDir()
            sshDir := filepath.Join(remoteHome, ".ssh")
            keys := filepath.Join(sshDir, "authorized_keys")
            if tc.existing != "" {
                if err := os.Mkdir(sshDir, 0755); err != nil {
                    t.Fatal(err)
                }
                if err := os.WriteFile(keys, []byte(tc.existing), 0644); err != nil {
                    t.Fatal(err)
                }
            }
            in := CloudBindInput{Name: "native", Instance: "inst-native", ReadyTimeout: time.Minute}
            authorized := 0
            ops.authorizeKey = func(ctx context.Context, target config.Target, inSSH ssh.ExecInput, stdin io.Reader) error {
                if ops.calls != 2*(authorized+1) || target.Cloud == nil || target.Cloud.Ref.ID != in.Instance || !inSSH.Batch {
                    t.Fatalf("authorization did not follow readiness on the bound instance: calls=%d target=%+v", ops.calls, target)
                }
                if len(inSSH.Args) != 3 || inSSH.Args[0] != "/bin/sh" || inSSH.Args[1] != "-c" || strings.Contains(inSSH.Args[2], "AAAAfixture") {
                    t.Fatalf("expected a fixed shell command without interpolated key: %v", inSSH.Args)
                }
                sent, err := io.ReadAll(stdin)
                if err != nil || string(sent) != key+"\n" {
                    t.Fatalf("expected the first key on stdin: %q, %v", sent, err)
                }
                cmd := exec.CommandContext(ctx, inSSH.Args[0], inSSH.Args[1:]...)
                cmd.Env = append(os.Environ(), "HOME="+remoteHome)
                cmd.Stdin = strings.NewReader(string(sent))
                if output, err := cmd.CombinedOutput(); err != nil {
                    t.Fatalf("remote command: %s (%v)", output, err)
                }
                authorized++
                return nil
            }
            for range 2 {
                if got, err := r.CloudBind(context.Background(), in); err != nil || got.Status != "ready" || !got.SSHKeyAuthorized {
                    t.Fatalf("bind: status=%s key authorized=%v err=%v", got.Status, got.SSHKeyAuthorized, err)
                }
            }
            want := key + "\n"
            if tc.existing != "" {
                want = tc.existing + "\n" + want
            }
            if contents, err := os.ReadFile(keys); err != nil || string(contents) != want || authorized != 2 {
                t.Fatalf("authorization did not preserve exactly one copy of the key: %q, attempts=%d, err=%v", contents, authorized, err)
            }
            for path, perm := range map[string]os.FileMode{sshDir: 0700, keys: 0600} {
                info, err := os.Stat(path)
                if err != nil {
                    t.Fatal(err)
                }
                if got := info.Mode().Perm(); got != perm {
                    t.Fatalf("%s mode is %o, want %o", path, got, perm)
                }
            }
        })
    }
}

func TestDefaultSSHPublicKeySkipsUnsafeLines(t *testing.T) {
    const fallback = "sk-ssh-ed25519@openssh.com AAAAlater"
    const preferred = "ssh-ed25519 AAAAfirst"
    home := t.TempDir()
    writeTestPublicKey(t, home, "id_rsa.pub", fallback+"\r\n")
    for _, bad := range []string{
        preferred + "\n" + fallback + "\n",
        preferred + "\rcomment\n",
        preferred + "\x00\n",
        preferred + "\n\n",
        "command=\"echo nope\" " + preferred + "\n",
    } {
        writeTestPublicKey(t, home, "id_ed25519.pub", bad)
        if got := defaultSSHPublicKey(home); got != fallback {
            t.Errorf("unsafe key %q was not skipped: got %q", bad, got)
        }
    }
    writeTestPublicKey(t, home, "id_ecdsa.pub", "ecdsa-sha2-nistp256 AAAAmiddle")
    if got := defaultSSHPublicKey(home); got != "ecdsa-sha2-nistp256 AAAAmiddle" {
        t.Fatalf("expected ECDSA before RSA and accepted without a newline, got %q", got)
    }
}

func TestCloudBindSSHKeyAuthorizationIsBestEffort(t *testing.T) {
    for _, probeFails := range []bool{false, true} {
        ops := &m4MockOps{}
        if probeFails {
            ops.err = errors.New("SSH probe failed")
        }
        authorized := false
        ops.authorizeKey = func(context.Context, config.Target, ssh.ExecInput, io.Reader) error {
            authorized = true
            return errors.New("authorized_keys is read-only")
        }
        r, _, _ := m4ResourcesFixture(t, &m4MockProvider{}, ops)
        writeTestPublicKey(t, r.HomeDir, "id_ed25519.pub", "ssh-ed25519 AAAAfixture\n")
        got, err := r.CloudBind(context.Background(), CloudBindInput{Name: "native", Instance: "inst-native"})
        if probeFails {
            if authorized || err == nil || got.Status != "not_bound" || got.SSHKeyAuthorized {
                t.Fatalf("failed readiness probe must prevent authorization: status=%s err=%v authorized=%v", got.Status, err, authorized)
            }
        } else if !authorized || err != nil || got.Status != "ready" || got.SSHKeyAuthorized {
            t.Fatalf("authorization failure must keep binding ready: status=%s err=%v authorized=%v", got.Status, err, authorized)
        }
    }
}

func TestCloudPowerNoGPUStartNoStockHintAndCloudRelease(t *testing.T) {
    p := &m4MockProvider{
        getStatus: func(_ int, r cloud.Ref) (cloud.Instance, error) {
            return cloud.Instance{Ref: r, Status: "stopped"}, nil
        },
    }
    r, _, oldBinding := m4ResourcesFixture(t, p, &m4MockOps{})

    // 1. Start --no-gpu passes NoGPU to approval and provider.
    var gotApproval CloudApproval
    res, err := r.CloudPower(context.Background(), CloudPowerInput{
        ID: "gpu", Start: true, NoGPU: true,
    }, func(_ context.Context, a CloudApproval) error {
        gotApproval = a
        return nil
    })
    if err != nil || !gotApproval.NoGPU || gotApproval.Operation != "start" || p.startNoGPU != 1 || res.Receipt.Status != "accepted" {
        t.Fatalf("unexpected no-gpu CloudPower: res=%+v err=%v approval=%+v noGPU=%d", res, err, gotApproval, p.startNoGPU)
    }

    // 2. Normal Start hitting NO_STOCK returns code NO_STOCK + Target + Hint for CLI next_actions.
    p.startErr = &cloud.APIError{Code: "NO_STOCK", NoStock: true}
    _, err = r.CloudPower(context.Background(), CloudPowerInput{ID: "gpu", Start: true, Yes: true}, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "NO_STOCK" || f.Hint != "cloud_start_no_stock_hint" || f.Params["Target"] != "gpu" {
        t.Fatalf("expected structured NO_STOCK with start hint, got %#v", err)
    }

    // 3. CloudRelease requires approval and releases via write-ahead receipt.
    if _, err := r.CloudRelease(context.Background(), CloudReleaseInput{ID: "gpu"}, nil); err == nil {
        t.Fatal("CloudRelease succeeded without --yes or approval callback")
    }
    var relApproval CloudApproval
    relRes, err := r.CloudRelease(context.Background(), CloudReleaseInput{ID: "gpu"}, func(_ context.Context, a CloudApproval) error {
        relApproval = a
        return nil
    })
    if err != nil || relApproval.Operation != "release" || relRes.Receipt == nil || relRes.Receipt.Operation != "release" || relRes.Receipt.Status != "completed" || !reflect.DeepEqual(p.released, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("unexpected CloudRelease: res=%+v err=%v approval=%+v released=%v", relRes, err, relApproval, p.released)
    }
}

func TestCloudSearchAndAcquirePopulateImageCompatibility(t *testing.T) {
    yes := true
    p := &m4MockProvider{
        catalogItems: []cloud.CatalogItem{
            {ID: "base-cuda128", Name: "PyTorch 2.8 CUDA 12.8", Kind: "base", Vendor: "nvidia", Architecture: "x86", CUDA: "12.8"},
        },
        offers: []cloud.Offer{
            {ID: "host-ok", Model: "RTX 2080 Ti", Vendor: "nvidia", Region: "beijing-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "0.880", Currency: "CNY"}},
        },
    }
    r, _, _ := m4ResourcesFixture(t, p, &m4MockOps{})
    img := "base-cuda128"
    if _, err := r.CloudSearch(context.Background(), CloudSearchInput{
        Plan:  CloudPlanInput{Explicit: cloud.Profile{AutoDL: cloud.AutoDLProfile{Image: &img}}},
        Limit: 20,
    }); err != nil {
        t.Fatal(err)
    }
    if p.searchPlan.AutoDL.Compatibility == nil || p.searchPlan.AutoDL.Compatibility.CUDA != "12.8" || p.searchPlan.AutoDL.Compatibility.Architecture != "x86" {
        t.Fatalf("CloudSearch did not populate image compatibility: %+v", p.searchPlan.AutoDL)
    }
    if p.searchPlan.QuoteLimit != 20 {
        t.Fatalf("CloudSearch quote limit = %d, want the scan limit of 20", p.searchPlan.QuoteLimit)
    }

    p.searchPlan = cloud.Plan{}
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:         "compat-gpu",
        Plan:         CloudPlanInput{Explicit: cloud.Profile{AutoDL: cloud.AutoDLProfile{Image: &img}}},
        Yes:          true,
        Limit:        20,
        ReadyTimeout: time.Minute,
    }, nil, nil)
    if err != nil || res.Binding == nil || res.Binding.Status != "ready" {
        t.Fatalf("single-shot CloudAcquire failed: res=%+v err=%v", res, err)
    }
    if p.searchPlan.AutoDL.Compatibility == nil || p.searchPlan.AutoDL.Compatibility.CUDA != "12.8" {
        t.Fatalf("single-shot CloudAcquire did not populate image compatibility: %+v", p.searchPlan.AutoDL)
    }
    if p.searchPlan.QuoteLimit != 0 {
        t.Fatalf("CloudAcquire set a non-default quote limit: %d", p.searchPlan.QuoteLimit)
    }
}

func TestCloudSearchCapsQuotesWithoutChangingWatchOrJSON(t *testing.T) {
    p := &m4MockProvider{}
    r, _, _ := m4ResourcesFixture(t, p, &m4MockOps{})
    ctx := context.Background()
    out, err := r.CloudSearch(ctx, CloudSearchInput{Limit: 100})
    if err != nil || p.searchPlan.QuoteLimit != 25 {
        t.Fatalf("CloudSearch quote limit = %d, err = %v", p.searchPlan.QuoteLimit, err)
    }
    data, err := json.Marshal(out.Plan)
    if err != nil {
        t.Fatal(err)
    }
    out.Plan.QuoteLimit = 0
    withoutLimit, err := json.Marshal(out.Plan)
    if err != nil || string(data) != string(withoutLimit) {
        t.Fatalf("ephemeral quote limit leaked to JSON: %s (%v)", data, err)
    }

    r.Cloud.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    wait := "1m"
    p.searchPlan = cloud.Plan{}
    if _, err := r.CloudWatch(ctx, CloudSearchInput{
        Limit: 100, Plan: CloudPlanInput{Explicit: cloud.Profile{WaitTimeout: &wait}},
    }, nil); err != nil || p.searchPlan.QuoteLimit != 0 {
        t.Fatalf("CloudWatch quote limit = %d, err = %v", p.searchPlan.QuoteLimit, err)
    }
}

type autoStopFakeCheck struct{}

func (autoStopFakeCheck) Check(context.Context, config.Target, string, bool) (ssh.Report, error) {
    return ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project"}, nil
}

type autoStopFakeSender struct{}

func (autoStopFakeSender) Sync(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error) {
    return ssh.Transfer{}, nil
}

type autoStopFakeRemote struct{}

func (autoStopFakeRemote) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    zero := 0
    return &wire.RunRecord{FormatVersion: 1, Request: req, Status: "succeeded", Phase: "command", ExitCode: &zero, SupervisorPID: 123}, nil
}
func (autoStopFakeRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    zero := 0
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "succeeded", Phase: "command", ExitCode: &zero, SupervisorPID: 123}}, nil
}
func (autoStopFakeRemote) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    return nil
}

func TestRunAndWaitAutoStopUseCloudPowerOffAPI(t *testing.T) {
    p := &m4MockProvider{}
    r, _, oldBinding := m4ResourcesFixture(t, p, &m4MockOps{})
    state := local.New(r.Config.StateDir)
    defer state.Close()
    if err := r.Config.Add(context.Background(), "static", config.Target{Destination: "user@example.com", RemoteBase: "~/projects"}, true); err != nil {
        t.Fatal(err)
    }
    settings, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    projDir := t.TempDir()
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state,
        Check:  autoStopFakeCheck{},
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   autoStopFakeSender{},
        Remote: autoStopFakeRemote{},
    }
    projects := &Projects{
        Config: r.Config, State: state, Settings: settings, Runs: runs, Cloud: r.Cloud, CWD: projDir,
        Puller: nil,
    }
    target := "gpu"
    wait := "1m"
    res, err := projects.Run(context.Background(), RunInput{
        Target: &target, Wait: &wait, AutoStop: true, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if err != nil || res.Run == nil || res.Run.AutoStop == nil {
        t.Fatalf("run --wait --auto-stop failed: res=%+v err=%v", res, err)
    }
    if res.Run.AutoStop.Method != "cloud_api" || res.Run.AutoStop.Instance != oldBinding.Ref.ID || res.Run.AutoStop.RequestID == "" {
        t.Fatalf("expected cloud_api auto_stop metadata, got %+v", res.Run.AutoStop)
    }
    if !reflect.DeepEqual(p.stopped, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("expected cloud Stop API called once, got %v", p.stopped)
    }

    // wait --auto-stop calls cloud Stop API once after waited runs finish.
    p.stopped = nil
    waitRes, err := projects.Wait(context.Background(), WaitInput{
        IDs: []string{res.Run.ID}, Timeout: time.Minute, AutoStop: true, Policy: CallPolicy{Batch: true},
    }, nil)
    if err != nil || len(waitRes.AutoStops) != 1 || waitRes.AutoStops[0].Method != "cloud_api" || !reflect.DeepEqual(p.stopped, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("wait --auto-stop failed: res=%+v err=%v stopped=%v", waitRes, err, p.stopped)
    }

    // wait --auto-stop rejects static non-cloud targets upfront.
    staticTarget := "static"
    staticRes, err := projects.Run(context.Background(), RunInput{
        Target: &staticTarget, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if err != nil || staticRes.Run == nil {
        t.Fatalf("static run failed: %v", err)
    }
    if _, err := projects.Wait(context.Background(), WaitInput{
        IDs: []string{staticRes.Run.ID}, Timeout: time.Minute, AutoStop: true, Policy: CallPolicy{Batch: true},
    }, nil); err == nil {
        t.Fatal("expected wait --auto-stop to reject static non-cloud target")
    }
    _ = sources.Plan{}
    _ = task.RunRef{}
}

func TestCloudBindPreservesRunModeAndExplicitReceiptRemoteBase(t *testing.T) {
    yes := true
    p := &m4MockProvider{
        offers: []cloud.Offer{
            {ID: "m-1", Model: "RTX 4090", Vendor: "nvidia", Region: "west-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "2.00", Currency: "CNY"}},
        },
    }
    ops := &m4MockOps{stdout: autoDLTmpMarker + "\n"}
    r, acc, oldBinding := m4ResourcesFixture(t, p, ops)

    // 1. Re-binding the exact same cloud instance preserves run_mode = "queue".
    if err := r.Config.SetRunMode(context.Background(), "gpu", config.RunQueue); err != nil {
        t.Fatal(err)
    }
    if _, err := r.CloudBind(context.Background(), CloudBindInput{
        Name: "gpu", Instance: oldBinding.Ref.ID, ReadyTimeout: time.Minute,
    }); err != nil {
        t.Fatal(err)
    }
    cfg, err := r.Config.Load()
    if err != nil || cfg.RunMode("gpu") != config.RunQueue {
        t.Fatalf("re-binding same cloud instance cleared run_mode: %+v %v", cfg.RunModes, err)
    }

    // 2. CloudAcquire with explicit RemoteBase == DefaultRemoteBase records RemoteBaseExplicit
    //    so CloudBind --request does NOT overwrite it with AutoDLRemoteBase.
    receipt, err := r.Cloud.Receipts.New(cloud.Receipt{
        Operation: "acquire", Account: "demo", Settings: acc,
        Target: "explicit-dir", RemoteBase: DefaultRemoteBase, RemoteBaseExplicit: true,
        Plan: cloud.Plan{Product: "standard"}, CreatedAt: time.Now().UTC(), Deadline: time.Now().UTC(),
        Status: "created", Instance: &cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "inst-exp"},
    })
    if err != nil || r.Cloud.Receipts.Save(receipt) != nil {
        t.Fatal(err)
    }
    bound, err := r.CloudBind(context.Background(), CloudBindInput{
        Request: receipt.ID, ReadyTimeout: time.Minute,
    })
    if err != nil || bound.RemoteBase != DefaultRemoteBase {
        t.Fatalf("CloudBind --request ignored RemoteBaseExplicit: bound=%+v err=%v", bound, err)
    }
}

type failingSecretStore struct{ err error }

func (f failingSecretStore) Get(context.Context, string) (string, error) { return "", f.err }
func (f failingSecretStore) Set(context.Context, string, string) error   { return f.err }
func (f failingSecretStore) Delete(context.Context, string) error        { return f.err }

type memSecretStore struct{ data map[string]string }

func (m *memSecretStore) Get(_ context.Context, k string) (string, error) {
    v, ok := m.data[k]
    if !ok {
        return "", errors.New("not found")
    }
    return v, nil
}
func (m *memSecretStore) Set(_ context.Context, k, v string) error { m.data[k] = v; return nil }
func (m *memSecretStore) Delete(_ context.Context, k string) error { delete(m.data, k); return nil }

func TestLoginSwitchingCredentialStoreSkipsBrokenOldStoreAndAccountMutationsRefreshSettings(t *testing.T) {
    r, _, _ := m4ResourcesFixture(t, &m4MockProvider{}, &m4MockOps{})
    ctx := context.Background()
    fileStore := &memSecretStore{data: map[string]string{}}
    r.Auth = &cloud.Authentication{
        Keyring: failingSecretStore{err: errors.New("broken keyring")},
        Files:   fileStore,
        Authenticate: func(_ context.Context, in cloud.LoginInput) (cloud.Session, error) {
            return cloud.Session{
                Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: in.Username},
                Username:  in.Username,
                PhoneArea: "+86",
                DeviceID:  "dev-1",
                Token:     "tok-1",
                Standard:  true,
            }, nil
        },
    }
    // Existing account points to broken keyring.
    oldAcc := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential: cloud.CredentialRef{
            Mode: "session", Key: "s_oldkey", Store: "keyring",
            Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
        },
    }
    if _, err := r.AddCloudAccount(ctx, CloudAccountInput{Name: "acct", Account: oldAcc, Replace: true}); err != nil {
        t.Fatal(err)
    }
    if _, ok := r.Settings.Cloud.Accounts["acct"]; !ok {
        t.Fatal("AddCloudAccount did not refresh r.Settings")
    }
    // Switching explicitly to --credential-store file must NOT read the broken keyring.
    targetStore := "file"
    res, err := r.Login(ctx, LoginInput{
        Name:            "acct",
        Username:        "13800000000",
        CredentialStore: &targetStore,
    }, CallPolicy{}, LoginPrompts{
        Password: func(context.Context) ([]byte, error) { return []byte("pw"), nil },
    })
    if err != nil || res.Store != "file" {
        t.Fatalf("switching credential store failed: res=%+v err=%v", res, err)
    }
    if _, err := r.RemoveCloudAccount(ctx, "acct"); err != nil {
        t.Fatal(err)
    }
    if _, ok := r.Settings.Cloud.Accounts["acct"]; ok {
        t.Fatal("RemoveCloudAccount did not refresh r.Settings")
    }
}
