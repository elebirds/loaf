package cli

import (
    "fmt"
    "io"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    sources "github.com/elebirds/loaf/internal/sync"
)

type waitedRun struct {
    execution.View
    TimedOut   bool `json:"timed_out"`
    FailedFast bool `json:"failed_fast,omitempty"`
    Examined   bool `json:"examined"`
}

func printResult(out io.Writer, data any, l *i18n.Localizer, ok bool) error {
    if handled, err := printQueue(out, data, l); handled {
        return err
    }
    if printCloud(out, data, l) {
        return nil
    }
    switch r := data.(type) {
    case versionResult:
        _, err := fmt.Fprintf(out, "loaf %s (%s/%s)\n", r.Version, r.OS, r.Arch)
        return err
    case client.AddResult:
        fmt.Fprintln(out, l.Text("added", map[string]any{"Target": r.Target, "Destination": r.Destination}))
    case client.TargetsResult:
        printTargets(out, r, l, false)
    case machineDetails:
        printTargets(out, r.TargetsResult, l, true)
    case client.RunModeResult:
        fmt.Fprintln(out, l.Text("machine_mode_saved", map[string]any{"Target": r.Target, "Mode": r.RunMode}))
    case client.SSHConfigResult:
        if r.Written {
            fmt.Fprintln(out, l.Text("machine_ssh_config_written", map[string]any{"Count": r.Targets, "Path": r.Path}))
            if r.IncludeAdded {
                fmt.Fprintln(out, l.Text("machine_ssh_config_include_added"))
            }
        } else {
            fmt.Fprint(out, r.Content)
        }
    case client.RemoveResult:
        fmt.Fprintln(out, l.Text("remove_done", map[string]any{"Target": r.Target}))
        if r.Selected {
            fmt.Fprintln(out, l.Text("remove_reselect"))
        }
    case client.UseResult:
        fmt.Fprintln(out, l.Text("selected", map[string]any{"Root": r.Root, "Target": r.Target}))
    case client.SyncResult:
        printSync(out, r, l)
    case client.UploadResult:
        printUpload(out, r, l, ok)
    case stopBatch:
        fmt.Fprintln(out, l.Text("stop_batch_summary", map[string]any{"Selected": r.Selected, "Completed": r.Stopped, "Total": r.AlreadyTerminal, "Failed": r.Failed}))
        for _, row := range r.Runs {
            if row.Error != nil {
                fmt.Fprintf(out, "  %s: %s (%s)\n", row.Result.ID, row.Error.Message, row.Error.Code)
            }
        }
    case pullBatch:
        for _, row := range r.Runs {
            printPull(out, row.Result, l, row.Error == nil)
            if row.Error != nil {
                fmt.Fprintln(out, row.Error.Code+": "+row.Error.Message)
            }
        }
        fmt.Fprintln(out, l.Text("pull_batch_summary", map[string]any{"Count": r.Completed, "Total": r.Selected, "Value": r.Failed, "Matched": r.Unexamined}))
    case execution.RunPreview:
        printPreview(out, r, l)
    case execution.OutputListing:
        printOutputs(out, r, l)
    case sources.PullResult:
        printPull(out, r, l, ok)
    case client.CleanBatch:
        printClean(out, r, l)
    case execution.LocalDetails:
        printLocalDetails(out, r, l)
    case execution.View:
        printRun(out, r, l)
    case waitedRun:
        printRunDetail(out, r.View, l, true)
        if r.FailedFast {
            fmt.Fprintln(out, l.Text("wait_failed_fast"))
        }
    case execution.WaitResult:
        for _, v := range r.Runs {
            printRunDetail(out, v, l, true)
        }
        if r.TimedOut {
            fmt.Fprintln(out, l.Text("wait_timed_out"))
        }
        if r.FailedFast {
            fmt.Fprintln(out, l.Text("wait_failed_fast"))
        }
        if r.StateErrors > 0 || r.Unexamined > 0 {
            fmt.Fprintln(out, l.Text("batch_state_errors", map[string]any{"Count": r.StateErrors, "Total": r.Unexamined}))
        }
        fmt.Fprintln(out, l.Text("wait_summary", map[string]any{"Count": r.Completed, "Total": r.Selected, "Value": r.QueryErrors, "Matched": r.Examined, "Bytes": r.Interrupted}))
        for _, stop := range r.AutoStops {
            printAutoStop(out, stop, l)
        }
    case execution.History:
        if r.Source == "local" {
            fmt.Fprintln(out, l.Text("inspect_local"))
        }
        for _, run := range r.Runs {
            printRunRow(out, run, l)
        }
        if len(r.Runs) == 0 {
            if len(r.Filters.Statuses) > 0 || r.Filters.Target != "" || r.Filters.Name != "" || len(r.Filters.Tags) > 0 || r.Filters.Since != nil || r.Filters.Until != nil {
                fmt.Fprintln(out, l.Text("ps_no_matches"))
            } else {
                fmt.Fprintln(out, l.Text("runs_empty"))
            }
        }
        if len(r.Filters.Statuses) > 0 || r.Filters.Target != "" || r.Filters.Name != "" || len(r.Filters.Tags) > 0 || r.Filters.Since != nil || r.Filters.Until != nil || r.Truncated {
            fmt.Fprintln(out, l.Text("ps_scan_summary", map[string]any{"Count": r.Examined, "Total": r.Eligible, "Matched": r.Matched}))
        }
        if r.Unresolved > 0 {
            fmt.Fprintln(out, l.Text("ps_unresolved"))
        }
        if r.Truncated {
            fmt.Fprintln(out, l.Text("runs_truncated"))
        }
        if unexamined := max(0, r.Eligible-r.Examined); r.StateErrors > 0 || unexamined > 0 {
            fmt.Fprintln(out, l.Text("batch_state_errors", map[string]any{"Count": r.StateErrors, "Total": unexamined}))
        }
    case checkBatch:
        printCheckBatch(out, r, l)
    case checkResult:
        printCheck(out, r, l)
    default:
        return fmt.Errorf("unsupported command result %T", data)
    }
    return nil
}
