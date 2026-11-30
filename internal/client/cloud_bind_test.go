package client

import (
    "context"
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
    "github.com/elebirds/loaf/internal/ssh"
)

func TestCloudBindRemoteBase(t *testing.T) {
    for _, tc := range []struct {
        name, stdout, want string
        explicit           *string
    }{
        {name: "writable AutoDL tmp", stdout: "noise line\n" + autoDLTmpMarker + "\n", want: AutoDLRemoteBase},
        {name: "fallback", want: DefaultRemoteBase},
        {name: "explicit override", stdout: autoDLTmpMarker + "\n", want: "~/my-custom-projects", explicit: new("~/my-custom-projects")},
    } {
        t.Run(tc.name, func(t *testing.T) {
            ops := &cloudBindOps{stdout: tc.stdout}
            resources, _, _ := cloudResourcesFixture(t, &cloudProviderFixture{}, ops)
            bound, err := resources.CloudBind(t.Context(), CloudBindInput{
                Name: "bound", Instance: "inst", RemoteBase: tc.explicit, ReadyTimeout: time.Minute,
            })
            if err != nil || bound.Status != "ready" || bound.RemoteBase != tc.want {
                t.Fatalf("expected %s, got %+v (%v)", tc.want, bound, err)
            }
            settings, err := resources.Config.Load()
            if err != nil || settings.Targets["bound"].RemoteBase != tc.want {
                t.Fatalf("binding did not persist remote base %s: %+v (%v)", tc.want, settings.Targets["bound"], err)
            }
            if tc.explicit != nil && !reflect.DeepEqual(ops.lastIn.Args, []string{"/bin/true"}) {
                t.Fatalf("explicit remote base should use /bin/true probe, got %v", ops.lastIn.Args)
            }
        })
    }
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
            ops := &cloudBindOps{}
            r, _, _ := cloudResourcesFixture(t, &cloudProviderFixture{}, ops)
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
    home := isolatedHome(t)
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
        ops := &cloudBindOps{}
        if probeFails {
            ops.err = errors.New("SSH probe failed")
        }
        authorized := false
        ops.authorizeKey = func(context.Context, config.Target, ssh.ExecInput, io.Reader) error {
            authorized = true
            return errors.New("authorized_keys is read-only")
        }
        r, _, _ := cloudResourcesFixture(t, &cloudProviderFixture{}, ops)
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

func TestCloudBindPreservesRunModeAndExplicitReceiptRemoteBase(t *testing.T) {
    yes := true
    p := &cloudProviderFixture{
        offers: []cloud.Offer{
            {ID: "m-1", Model: "RTX 4090", Vendor: "nvidia", Region: "west-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "2.00", Currency: "CNY"}},
        },
    }
    ops := &cloudBindOps{stdout: autoDLTmpMarker + "\n"}
    r, acc, oldBinding := cloudResourcesFixture(t, p, ops)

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
