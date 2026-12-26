package cli

import (
    "fmt"
    "io"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    sources "github.com/elebirds/loaf/internal/sync"
)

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
    case execution.RunPreview:
        printPreview(out, r, l)
    case client.OutputPath:
        _, err := fmt.Fprintln(out, r.Path)
        return err
    case sources.PullResult:
        printPull(out, r, l, ok)
    case client.CleanBatch:
        printClean(out, r, l)
    case execution.LocalDetails:
        printLocalDetails(out, r, l)
    case execution.View:
        printRunDetail(out, r, l, r.TimedOut != nil)
    case execution.History:
        fmt.Fprintln(out, l.Text("inspect_local"))
        for _, run := range r.Runs {
            printRunRow(out, run, l)
        }
        if len(r.Runs) == 0 {
            fmt.Fprintln(out, l.Text("ps_no_matches"))
        }
        if r.Truncated {
            fmt.Fprintln(out, l.Text("runs_truncated"))
        }
    case checkResult:
        printCheck(out, r, l)
    default:
        return fmt.Errorf("unsupported command result %T", data)
    }
    return nil
}
