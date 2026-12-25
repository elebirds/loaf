package client

import (
    "bytes"
    "context"
    "errors"
    "io"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
)

const (
    // DefaultRemoteBase is the fallback managed project directory on remote machines.
    DefaultRemoteBase = "~/.local/share/loaf/projects"
    // AutoDLRemoteBase is preferred automatically on AutoDL instances when /root/autodl-tmp is writable.
    AutoDLRemoteBase = "/root/autodl-tmp/loaf/projects"
    // ColabRemoteBase is the default managed directory label for Colab runtimes.
    ColabRemoteBase = "/content/loaf/projects"

    maxReadyTimeout = 10 * time.Minute
    // DefaultCloneReadyTimeout is the recommended readiness timeout for clone data-disk copies.
    DefaultCloneReadyTimeout = 30 * time.Minute
    // MaxCloneReadyTimeout is the upper readiness bound for large clone data-disk copies.
    MaxCloneReadyTimeout = 2 * time.Hour

    autoDLTmpMarker   = "LOAF_AUTODL_TMP_WRITABLE"
    autoDLProbeScript = `if [ -d /root/autodl-tmp ] && [ -w /root/autodl-tmp ]; then printf "LOAF_AUTODL_TMP_WRITABLE\n"; fi`

    authorizeSSHKeyScript = `set -eu
IFS= read -r key
umask 077
dir="${HOME:?}/.ssh"
keys="$dir/authorized_keys"
mkdir -p "$dir"
chmod 700 "$dir"
: >> "$keys"
chmod 600 "$keys"
if grep -qxF -- "$key" "$keys"; then
    exit 0
else
    [ "$?" -eq 1 ] || exit 1
fi
{
    if [ -n "$(tail -c 1 "$keys")" ]; then printf '\n'; fi
    printf '%s\n' "$key"
} >> "$keys"`

    cloneStoppedStallPolls = 3
    cloneErrorStallPolls   = 6
)

type limitedBuffer struct {
    buf   bytes.Buffer
    limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
    if remain := b.limit - b.buf.Len(); remain > 0 {
        if len(p) > remain {
            _, _ = b.buf.Write(p[:remain])
        } else {
            _, _ = b.buf.Write(p)
        }
    }
    return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

func hasMarkerLine(output, marker string) bool {
    return slices.Contains(strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n"), marker)
}

func (c *Resources) binding(in CloudSelect, id string) (cloud.Binding, error) {
    b, err := c.localBinding(in, id)
    if err == nil && c.Cloud == nil {
        err = fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    return b, err
}

// localBinding resolves frozen settings without opening providers or credentials.
func (c *Resources) localBinding(in CloudSelect, id string) (cloud.Binding, error) {
    var b cloud.Binding
    if target, ok := c.Settings.Targets[id]; ok && target.Cloud != nil {
        b = *target.Cloud
        if in.Account != nil && *in.Account != b.Ref.Account {
            return b, fault.New("BAD_CONFIG", "cloud_account_mismatch", nil)
        }
        if in.Product != nil && *in.Product != b.Ref.Product {
            return b, fault.New("BAD_CONFIG", "cloud_product_mismatch", nil)
        }
    } else {
        name := c.Settings.Cloud.DefaultAccount
        if in.Account != nil {
            name = *in.Account
        }
        a, ok := c.Settings.Cloud.Accounts[name]
        if !ok {
            return b, fault.New("BAD_CONFIG", "cloud_account_unknown", nil)
        }
        b = cloud.Binding{Ref: cloud.Ref{Provider: a.Provider, Product: selectedProduct(in, a, ""), Account: name, ID: id}, Settings: a}
    }
    if !config.ValidCloudBinding(b) {
        return b, cloudConfigError()
    }
    return b, nil
}

// CloudBind recovers an acquisition or attaches an explicitly selected instance.
func (c *Resources) CloudBind(ctx context.Context, in CloudBindInput) (CloudBinding, error) {
    if (in.Instance == "") == (in.Request == "") || (in.Name != "" && !config.ValidName(in.Name)) || (in.Name == "" && in.Request == "") || in.ReadyTimeout < 0 {
        return CloudBinding{}, cloudConfigError()
    }
    remote := DefaultRemoteBase
    if in.RemoteBase != nil {
        remote = *in.RemoteBase
    }
    var b cloud.Binding
    var saved cloud.Receipt
    var err error
    if in.Request != "" {
        saved, err = c.CloudRequest(ctx, in.Select, in.Request)
        if err != nil {
            return CloudBinding{}, err
        }
        if in.Name == "" {
            in.Name = saved.Target
        }
        if saved.Instance == nil || saved.Operation != "acquire" || saved.Target != in.Name || saved.Status != "created" && saved.Status != "ready" {
            return CloudBinding{}, cloudConfigError()
        }
        b = cloud.Binding{Ref: *saved.Instance, Settings: saved.Settings}
        if in.RemoteBase == nil && saved.RemoteBase != "" {
            remote = saved.RemoteBase
        }
    } else {
        b, err = c.binding(in.Select, in.Instance)
        if err != nil {
            return CloudBinding{}, err
        }
    }
    maxReady := maxReadyTimeout
    readyTimeout := in.ReadyTimeout
    if saved.Plan.Clone != nil || in.Request == "" {
        maxReady = MaxCloneReadyTimeout
    }
    if in.DefaultReadyTimeout {
        if saved.Plan.Clone != nil {
            readyTimeout = DefaultCloneReadyTimeout
        } else {
            readyTimeout = 5 * time.Minute
        }
    }
    if readyTimeout > maxReady {
        return CloudBinding{}, cloudConfigError()
    }
    if in.RemoteBase == nil && in.Request == "" {
        if saved, ok := c.Settings.Targets[in.Name]; ok && saved.Cloud != nil && *saved.Cloud == b && saved.RemoteBase != "" {
            remote = saved.RemoteBase
        }
    }
    autoDetect := in.RemoteBase == nil && !saved.RemoteBaseExplicit && (remote == "" || remote == DefaultRemoteBase)
    if remote == "" {
        remote = DefaultRemoteBase
    }
    if !config.ValidRemotePath(remote) {
        return CloudBinding{}, cloudConfigError()
    }
    result, err := c.bindCloud(ctx, in.Name, b, remote, in.Replace, autoDetect, readyTimeout, saved.Plan.Clone, in.Progress)
    if in.Request != "" {
        result.Request = &saved
    }
    if err == nil && in.Request != "" {
        err = c.Cloud.MarkReady(ctx, in.Request, b.Ref)
        if err == nil {
            result.Request.Status = "ready"
        }
    }
    return result, err
}

func (c *Resources) bindCloud(ctx context.Context, name string, b cloud.Binding, remote string, replace, autoDetect bool, ready time.Duration, clone *cloud.CloneSource, progress ...func(cloud.Event) error) (CloudBinding, error) {
    result := CloudBinding{Target: name, Instance: b.Ref, Status: "not_bound", RemoteBase: remote}
    if !config.ValidCloudBinding(b) {
        return result, fault.New("BAD_CONFIG", "cloud_config", nil)
    }
    target := config.Target{Cloud: &b, RemoteBase: remote}
    current, err := c.Config.Load()
    if err != nil {
        return result, err
    }
    if saved, ok := current.Targets[name]; ok {
        if saved.Cloud != nil && *saved.Cloud == b {
            target.Args = append([]string{}, saved.Args...)
        } else if !replace {
            return result, fault.New("BAD_CONFIG", "target_exists", map[string]any{"Target": name})
        }
    }
    if b.Ref.Provider != "colab" && c.Operations == nil {
        return result, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    window := ready
    if window == 0 {
        window = 20 * time.Second
    }
    deadline, cancel := context.WithTimeout(ctx, window)
    defer cancel()
    var provider cloud.Provider
    probes := 0
    started := time.Now()
    var waited time.Duration
    stoppedWhileCopying := 0
    consecutiveGetFailures := 0
    emit := func(stage string, failure error, next *time.Time) error {
        if len(progress) == 0 || progress[0] == nil {
            return nil
        }
        return progress[0](cloud.Event{Type: stage, At: time.Now().UTC(), Instance: &b.Ref, Target: name, ProbeAttempts: probes, ElapsedMS: time.Since(started).Milliseconds(), FailureKind: ssh.FailureKind(failure), FailureReason: ssh.FailureReason(failure), NextCheckAt: next})
    }
    for {
        if ctx.Err() != nil {
            return result, ctx.Err()
        }
        var observed cloud.Instance
        var failure error
        if provider == nil {
            provider, failure = c.Cloud.Open(deadline, b.Ref.Account, b.Settings, b.Ref.Product)
            failure = cloud.Failure(failure)
        }
        if failure == nil {
            observed, failure = provider.Get(deadline, b.Ref)
            failure = cloud.Failure(failure)
        }
        if ctx.Err() != nil {
            return result, ctx.Err()
        }
        if failure != nil && !retryableReadiness(failure) {
            return result, failure
        }
        if failure != nil {
            consecutiveGetFailures++
            if clone != nil && ready > 0 && consecutiveGetFailures >= cloneErrorStallPolls {
                return result, cloneReadinessFailure(failure)
            }
        } else {
            consecutiveGetFailures = 0
            if clone != nil {
                result.CloneDataStatus = observed.CloneDataStatus
                if b.Ref == clone.Instance || observed.Region != clone.Region {
                    return result, fault.New("BAD_CONFIG", "cloud_clone_region", nil)
                }
                if observed.CloneDataStatus == "failed" {
                    return result, fault.New("CLONE_FAILED", "cloud_clone_failed", map[string]any{"ID": b.Ref.ID})
                }
                if observed.Status == "stopped" && observed.CloneDataStatus != "succeeded" {
                    stoppedWhileCopying++
                    if ready > 0 && stoppedWhileCopying >= cloneStoppedStallPolls {
                        return result, cloneReadinessFailure(fault.New("CLOUD_NOT_READY", "cloud_clone_stalled", nil))
                    }
                } else {
                    stoppedWhileCopying = 0
                }
            }
        }
        stage := "starting"
        if clone != nil {
            if observed.CloneDataStatus == "copying" || (observed.Status == "running" && observed.CloneDataStatus != "succeeded") {
                stage = "copying"
            }
        }
        if e := emit(stage, failure, nil); e != nil {
            return result, e
        }
        if failure == nil && observed.Status == "running" && (clone == nil || observed.CloneDataStatus == "succeeded") {
            stage = "connecting"
            probes++
            if e := emit(stage, nil, nil); e != nil {
                return result, e
            }
            if rp, isProxy := provider.(cloud.RuntimeProxy); isProxy && b.Ref.Provider == "colab" {
                probe, stop := context.WithTimeout(deadline, 15*time.Second)
                _, failure = rp.Proxy(probe, b.Ref)
                failure = cloud.Failure(failure)
                retry := retryableReadiness(failure) || errors.Is(probe.Err(), context.DeadlineExceeded) && deadline.Err() == nil
                stop()
                if ctx.Err() != nil {
                    return result, ctx.Err()
                }
                if failure == nil {
                    if target.RemoteBase == DefaultRemoteBase {
                        target.RemoteBase = ColabRemoteBase
                    }
                    latest, err := c.Config.Load()
                    if err != nil {
                        return result, err
                    }
                    prev, exists := latest.Targets[name]
                    sameBinding := prev.Cloud != nil && *prev.Cloud == b
                    if err := c.Config.Add(ctx, name, target, replace || sameBinding); err != nil {
                        return result, err
                    }
                    if exists && (prev.Cloud == nil || prev.Cloud.Ref != b.Ref) {
                        delete(latest.RunModes, name)
                    }
                    latest.Targets[name] = target
                    c.Settings.Targets, c.Settings.RunModes = latest.Targets, latest.RunModes
                    result.RemoteBase = target.RemoteBase
                    result.Status = "ready"
                    return result, nil
                }
                if !retry {
                    return result, readinessFailure(failure)
                }
            } else {
                probeArgs := []string{"/bin/true"}
                var probeOut limitedBuffer
                var stdout io.Writer = io.Discard
                if autoDetect && b.Ref.Provider == "autodl" {
                    probeArgs = []string{"/bin/sh", "-c", autoDLProbeScript}
                    probeOut.limit = 4096
                    stdout = &probeOut
                }
                probe, stop := context.WithTimeout(deadline, 10*time.Second)
                _, failure = c.Operations.Exec(probe, target, ssh.ExecInput{Args: probeArgs, Batch: true}, nil, stdout, io.Discard)
                retry := retryableReadiness(failure) || errors.Is(probe.Err(), context.DeadlineExceeded) && deadline.Err() == nil
                stop()
                if ctx.Err() != nil {
                    return result, ctx.Err()
                }
                if failure == nil {
                    if autoDetect && b.Ref.Provider == "autodl" && hasMarkerLine(probeOut.String(), autoDLTmpMarker) {
                        target.RemoteBase = AutoDLRemoteBase
                    }
                    // The alias may have changed during the wait. An idempotent
                    // rebind may only replace the same binding without --replace.
                    latest, err := c.Config.Load()
                    if err != nil {
                        return result, err
                    }
                    prev, exists := latest.Targets[name]
                    sameBinding := prev.Cloud != nil && *prev.Cloud == b
                    if err := c.Config.Add(ctx, name, target, replace || sameBinding); err != nil {
                        return result, err
                    }
                    if exists {
                        if prev.Cloud == nil || prev.Cloud.Ref != b.Ref {
                            delete(latest.RunModes, name)
                        }
                        refreshManagedSSHConfig(c.Config, c.HomeDir)
                    }
                    latest.Targets[name] = target
                    c.Settings.Targets, c.Settings.RunModes = latest.Targets, latest.RunModes
                    result.RemoteBase = target.RemoteBase
                    result.Status = "ready"
                    result.SSHKeyAuthorized = c.authorizeDefaultSSHKey(deadline, target)
                    return result, nil
                }
                if !retry {
                    return result, readinessFailure(failure)
                }
            }
        }
        if ready == 0 || deadline.Err() != nil || (clone != nil && waited >= ready) {
            if clone != nil {
                return result, cloneReadinessFailure(failure)
            }
            return result, readinessFailure(failure)
        }
        step := 5 * time.Second
        next := time.Now().Add(step).UTC()
        if e := emit(stage, failure, &next); e != nil {
            return result, e
        }
        if e := c.waitReady(deadline, step); e != nil {
            if ctx.Err() != nil {
                return result, ctx.Err()
            }
            if clone != nil {
                return result, cloneReadinessFailure(failure)
            }
            return result, readinessFailure(failure)
        }
        waited += step
    }
}

// Authorizing a public key helps native SSH clients that cannot use Loaf's
// askpass. The authenticated readiness probe remains sufficient for binding.
func (c *Resources) authorizeDefaultSSHKey(ctx context.Context, target config.Target) bool {
    if ctx.Err() != nil {
        return false
    }
    home, err := sshHomeDir(c.HomeDir)
    if err != nil {
        return false
    }
    key := defaultSSHPublicKey(home)
    if key == "" {
        return false
    }
    attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
    defer cancel()
    result, err := c.Operations.Exec(attempt, target, ssh.ExecInput{
        Args: []string{"/bin/sh", "-c", authorizeSSHKeyScript}, Batch: true,
    }, strings.NewReader(key+"\n"), io.Discard, io.Discard)
    return err == nil && result.Status == "succeeded"
}

func defaultSSHPublicKey(home string) string {
    for _, name := range []string{"id_ed25519.pub", "id_ecdsa.pub", "id_rsa.pub"} {
        path := filepath.Join(home, ".ssh", name)
        info, err := os.Stat(path)
        if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 64<<10 {
            continue
        }
        data, err := os.ReadFile(path)
        if err != nil {
            continue
        }
        key, crlf := strings.CutSuffix(string(data), "\r\n")
        if !crlf {
            key = strings.TrimSuffix(key, "\n")
        }
        if !strings.ContainsAny(key, "\r\n\x00") && (strings.HasPrefix(key, "ssh-") || strings.HasPrefix(key, "ecdsa-") || strings.HasPrefix(key, "sk-")) {
            return key
        }
    }
    return ""
}

func retryableReadiness(err error) bool {
    var api *cloud.APIError
    return errors.As(err, &api) && api.Transient || ssh.RetryableConnection(err)
}

func readinessFailure(err error) error {
    f := fault.Wrap("CLOUD_NOT_READY", "cloud_not_ready", err)
    f.Hint = "cloud_connect_hint"
    switch ssh.FailureKind(err) {
    case "host_trust":
        f.Hint = "cloud_connect_trust_hint"
        if ssh.FailureReason(err) == "host_key_changed" {
            f.Hint = "cloud_connect_changed_hint"
        }
    case "authentication":
        f.Hint = "cloud_connect_auth_hint"
    }
    return fault.At(f, "cloud_readiness")
}

func cloneReadinessFailure(err error) error {
    f := fault.Wrap("CLOUD_NOT_READY", "cloud_clone_not_ready", err)
    f.Hint = "cloud_clone_wait_hint"
    return fault.At(f, "cloud_readiness")
}

func (c *Resources) waitReady(ctx context.Context, delay time.Duration) error {
    if c.ReadyWait != nil {
        return c.ReadyWait(ctx, delay)
    }
    timer := time.NewTimer(delay)
    defer timer.Stop()
    select {
    case <-ctx.Done():
        return ctx.Err()
    case <-timer.C:
        return nil
    }
}
