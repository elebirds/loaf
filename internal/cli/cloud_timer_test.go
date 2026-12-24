package cli

import (
    "context"
    "encoding/json"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/wire"
)

type timerFixture struct {
    *instanceCLI
    at                         *time.Time
    schedules, stops, restarts int
    lost                       bool
}

func (p *timerFixture) QuoteDisk(ctx context.Context, ref cloud.Ref, target int) (cloud.DiskQuote, error) {
    q, err := p.instanceCLI.QuoteDisk(ctx, ref, target)
    q.RestartRequired = p.starts > 0 && target > q.CurrentGB
    return q, err
}

func (p *timerFixture) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    v, _ := p.instanceCLI.Get(ctx, ref)
    v.ShutdownKnown = true
    v.ShutdownAt = p.at
    return v, nil
}
func (p *timerFixture) SetShutdown(ctx context.Context, ref cloud.Ref, at *time.Time) error {
    p.schedules++
    p.at = at
    if p.lost {
        return &cloud.APIError{Code: "TRANSPORT", Unconfirmed: true}
    }
    return nil
}
func (p *timerFixture) Stop(context.Context, cloud.Ref) error    { p.stops++; return nil }
func (p *timerFixture) Restart(context.Context, cloud.Ref) error { p.restarts++; return nil }

func timedCloud(t *testing.T) (testOptions, *timerFixture, *runRemote) {
    o, base := uxFixture(t)
    runs, remote := runFixture(t)
    o.Runs = runs.Runs
    o.Runs.Index = o.State
    p := &timerFixture{instanceCLI: &instanceCLI{uxCloud: base, starts: 1}}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    target := config.Target{RemoteBase: "~/projects", Cloud: &cloud.Binding{Settings: cfg.Cloud.Accounts["main"], Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "old"}}}
    if err := o.Config.Add(t.Context(), "gpu", target, false); err != nil {
        t.Fatal(err)
    }
    return o, p, remote
}

func TestTimerEditsNeverPowerOff(t *testing.T) {
    o, p, _ := timedCloud(t)
    for _, args := range [][]string{{"--after", "0s"}, {"--after", "1m"}, {"--extend", "3s"}, {"--after", "1h", "--extend", "30m"}, {"--at", "2027-01-01T01:00"}, {"--after", "1h", "--wait", "1m"}, {"--after", "1h", "--wait", "0s"}, {"--at", "2030-01-01T12:00:00+24:00"}, {"--cancel-schedule=false"}, {"--at", "2000-01-01T12:00:00Z"}} {
        code, out, stderr := run(t, o, append([]string{"cloud", "stop", "gpu", "-y", "--json"}, args...)...)
        if code != 2 || stderr != "" || p.stops+p.schedules != 0 {
            t.Fatal(args, code, out, stderr, p.stops)
        }
    }
    at := time.Now().UTC().Truncate(time.Minute).Add(4 * time.Hour)
    for i, args := range [][]string{{"--after", "2h"}, {"--at", at.Format(time.RFC3339)}, {"--extend", "1h"}, {"--cancel-schedule"}, {"--cancel-schedule"}} {
        code, out, stderr := run(t, o, append([]string{"cloud", "stop", "gpu", "-y", "--json"}, args...)...)
        if code != 0 || stderr != "" || !strings.Contains(out, `"operation":"schedule"`) || p.stops != 0 || p.schedules != min(i+1, 4) {
            t.Fatal(args, code, out, stderr, p.stops, p.schedules)
        }
        if i == 2 && !p.at.Equal(at.Add(time.Hour)) || i >= 3 && p.at != nil {
            t.Fatal(p.at)
        }
    }
}

func TestScheduledRunArmsAfterSyncAndBeforeLaunch(t *testing.T) {
    for _, lost := range []bool{true, false} {
        o, p, remote := timedCloud(t)
        p.lost = lost
        args := []string{"run", "--target", "gpu", "--direct", "--max-runtime", "1h", "--auto-stop", "--shutdown-after", "2h", "--json", "--", "python", "--shutdown-after", "literal"}
        preview := append([]string{"run", "--dry-run"}, args[1:]...)
        code, out, stderr := run(t, o, preview...)
        if code != 0 || stderr != "" || !strings.Contains(out, `"shutdown":{"after":"2h0m0s"}`) || p.schedules != 0 || remote.req.Action != "" {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, args...)
        if stderr != "" || !json.Valid([]byte(out)) || p.schedules != 1 || p.stops != 0 || !strings.Contains(out, `"shutdown":`) {
            t.Fatal(code, out, stderr, p.schedules)
        }
        if lost {
            if code != 3 || !strings.Contains(out, `"submission":"preparing"`) || remote.req.Action != "" {
                t.Fatal(code, out, remote.req)
            }
        } else if code != 0 || remote.req.Action != "launch" || remote.req.MaxRuntimeMillis != 3600000 || !remote.req.AutoStop || len(remote.req.Args) != 3 || remote.req.Args[2] != "literal" {
            t.Fatal(code, out, remote.req)
        }
    }
}

func TestRunTimerRejectsQueueAndStatic(t *testing.T) {
    o, p, remote := timedCloud(t)
    for _, args := range [][]string{{"run", "--target", "gpu", "--queue"}, {"run", "--target", "lab"}} {
        if args[2] == "lab" {
            if code, out, _ := run(t, o, "machine", "add", "lab", "--ssh", "lab", "--json"); code != 0 {
                t.Fatal(out)
            }
        }
        code, out, stderr := run(t, o, append(args, "--shutdown-after", "2h", "--json", "--", "echo")...)
        if code != 2 || p.schedules != 0 || remote.req.Action != "" {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestTimerAcquisitionPreviewAndFailure(t *testing.T) {
    o, p, _ := timedCloud(t)
    args := []string{"cloud", "acquire", "fresh", "--image", "base-1", "--shutdown-after", "4h", "--data-disk", "200GB", "--json"}
    code, out, stderr := run(t, o, append(args, "--dry-run")...)
    if code != 0 || stderr != "" || p.creates != 0 || !strings.Contains(out, "--data-disk=200GB") || !strings.Contains(out, "--shutdown-after=4h") || strings.Contains(out, "--expand-data-disk=") {
        t.Fatal(code, out, stderr)
    }
    if code, out, _ := run(t, o, append(args, "--expand-data-disk", "100", "-y")...); code != 2 || p.creates != 0 {
        t.Fatal(code, out)
    }
    p.lost = true
    code, out, stderr = run(t, o, append(args, "-y")...)
    if code != 3 || p.creates != 1 || p.schedules != 1 || !strings.Contains(out, "only-instance") || !strings.Contains(out, "reconcile_schedule") || !strings.Contains(out, "resume_binding") {
        t.Fatal(code, out, stderr)
    }
    if code, out, _ := run(t, o, append(args, "-y")...); code == 0 || p.creates != 1 || p.schedules != 1 {
        t.Fatal(code, out)
    }
}

func TestScheduledStartAndResizeRestart(t *testing.T) {
    o, p, remote := timedCloud(t)
    p.starts = 0
    code, out, stderr := run(t, o, "cloud", "start", "gpu", "--shutdown-after", "2h", "-y", "--json")
    if code != 0 || p.starts != 1 || p.schedules != 1 || p.at == nil {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "cloud", "resize", "gpu", "--data-disk", "200GB", "--max-storage-daily-price", "2.00", "--restart", "-y", "--json")
    if code != 0 || p.expanded != 1 || p.restarts != 1 || p.stops != 0 || remote.req.Action != wire.ActionCheckIdle || !strings.Contains(out, `"restart":`) || !strings.Contains(out, `"status":"accepted"`) || !strings.Contains(out, `"status":"completed"`) {
        t.Fatal(code, out, stderr, remote.req)
    }
    code, out, stderr = run(t, o, "cloud", "restart", "gpu", "--max-compute-hourly-price", "1.00", "-y", "--json")
    if code != 1 || p.restarts != 1 || !strings.Contains(out, "PRICE_LIMIT_EXCEEDED") {
        t.Fatal(code, out, stderr)
    }
}

func TestTimerInteractiveConfirmation(t *testing.T) {
    o, p, _ := timedCloud(t)
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    code, out, diagnostic := run(t, o, "--lang", "zh-Hans", "cloud", "stop", "gpu", "--after", "2h", "-i")
    if code != 0 || !strings.Contains(diagnostic, "整台实例") || !strings.Contains(out, "定时关机") || p.schedules != 1 || p.stops != 0 {
        t.Fatal(code, out, diagnostic)
    }
}

func TestResizeRestartSkipsStoppedOrUnverifiedMachine(t *testing.T) {
    for _, stopped := range []bool{true, false} {
        o, p, _ := timedCloud(t)
        if stopped {
            p.starts = 0
        }
        o.Runs.Runner = nil
        code, out, diagnostic := run(t, o, "cloud", "resize", "gpu", "--data-disk", "200GB", "--restart", "--max-storage-daily-price", "2.00", "-y", "--json")
        if p.expanded != 1 || p.restarts != 0 || p.stops != 0 || !strings.Contains(out, `"status":"completed"`) || stopped && code != 0 || !stopped && (code == 0 || !strings.Contains(out, "SHUTDOWN_UNVERIFIED") || !strings.Contains(out, `"status":"failed"`)) {
            t.Fatal(stopped, code, out, diagnostic)
        }
    }
}
