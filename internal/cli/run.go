package cli

import (
    "fmt"
    "io"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

func printRun(out io.Writer, v execution.View, l *i18n.Localizer) {
    printRunDetail(out, v, l, false)
}

func printRunDetail(out io.Writer, v execution.View, l *i18n.Localizer, showDuration bool) {
    state := localizedRunState(v.Status, l)
    notSubmitted := v.Reason == "NOT_SUBMITTED"
    if notSubmitted {
        state = localizedRunReason(v.Reason, l)
    } else if v.Status == "unknown" && v.Queue != nil {
        state = localizedQueueState(v.Queue.State, l)
    }
    fmt.Fprintf(out, "%s  %s  %s", v.ID, v.Target, state)
    if v.Name != "" {
        fmt.Fprintf(out, "  %q", v.Name)
    }
    if len(v.Tags) > 0 {
        fmt.Fprintf(out, "  %v", v.Tags)
    }
    if v.Status == "unknown" && v.Submission == "submitted" {
        fmt.Fprintf(out, "  %s", l.Text("run_submission_confirmed"))
    }
    if v.Submission == "uncertain" {
        fmt.Fprintf(out, "  %s", l.Text("run_submission_uncertain"))
    }
    if v.Submission == "preparing" && v.Queue == nil && !notSubmitted {
        fmt.Fprintf(out, "  %s", l.Text("run_submission_preparing"))
    }
    if v.Phase != "" {
        fmt.Fprintf(out, "  %s", localizedRunPhase(v.Phase, l))
    }
    if showDuration {
        printRunDuration(out, v, l)
    }
    if v.ExitCode != nil {
        fmt.Fprintf(out, "  %s", l.Text("run_exit", map[string]any{"Value": *v.ExitCode}))
    }
    if v.Signal != "" {
        fmt.Fprintf(out, "  %s", v.Signal)
    }
    if v.Reason != "" && !notSubmitted {
        fmt.Fprintf(out, "  %s", localizedRunReason(v.Reason, l))
    }
    if v.CleanedAt != nil {
        fmt.Fprintf(out, "  %s", l.Text("clean_status_cleaned"))
    } else if v.CleanupPending {
        fmt.Fprintf(out, "  %s", l.Text("clean_status_pending"))
    }
    if v.QueryInterrupted {
        fmt.Fprintf(out, "  %s", l.Text("wait_interrupted_row"))
    }
    if v.QueryError != "" {
        fmt.Fprintf(out, "  %s: %s", l.Text("run_query"), v.QueryError)
    }
    if v.StateError != "" {
        fmt.Fprintf(out, "  %s", l.Text("run_state_save_failed", map[string]any{"Code": v.StateError}))
    }
    fmt.Fprintln(out)
    if v.LastObservation != nil {
        fmt.Fprintln(out, l.Text("last_observation", map[string]any{"Value": localizedRunState(v.LastObservation.Status, l), "Code": localizedRunPhase(v.LastObservation.Phase, l), "Stage": v.LastObservation.ObservedAt.Format(time.RFC3339)}))
        if v.LastObservation.ExitCode != nil {
            fmt.Fprintln(out, l.Text("last_observed_exit", map[string]any{"Value": *v.LastObservation.ExitCode}))
        }
    }
    if v.LastQueryFailure != nil {
        fmt.Fprintln(out, l.Text("last_query_failure", map[string]any{"Code": v.LastQueryFailure.Code, "Stage": v.LastQueryFailure.Stage, "Value": v.LastQueryFailure.ObservedAt.Format(time.RFC3339)}))
    }
    if v.Log != nil {
        fmt.Fprint(out, v.Log.Text)
        if v.Log.Truncated {
            fmt.Fprintln(out, l.Text("logs_truncated"))
        }
    } else if (v.Status == "failed" || v.Status == "lost") && v.LogTail != "" {
        fmt.Fprintln(out, l.Text("run_log_tail"))
        fmt.Fprint(out, v.LogTail)
        if !strings.HasSuffix(v.LogTail, "\n") {
            fmt.Fprintln(out)
        }
    }
    if v.Pull != nil {
        printPull(out, *v.Pull, l, true)
    }
    if v.Shutdown != nil {
        fmt.Fprintln(out, timerResult(l, *v.Shutdown))
    }
    if v.AutoStop != nil {
        printAutoStop(out, *v.AutoStop, l)
    }
}

func printRunDuration(out io.Writer, v execution.View, l *i18n.Localizer) {
    if v.DurationMillis == nil {
        return
    }
    ms := *v.DurationMillis
    seconds := ms / 1000
    var duration string
    switch {
    case seconds >= 3600:
        duration = fmt.Sprintf("%dh%02dm%02ds", seconds/3600, seconds/60%60, seconds%60)
    case seconds >= 60:
        duration = fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
    case seconds > 0:
        duration = fmt.Sprintf("%ds", seconds)
    default:
        duration = (time.Duration(ms) * time.Millisecond).String()
    }
    fmt.Fprintf(out, "  %s", l.Text("run_duration", map[string]any{"Value": duration}))
}

func printAutoStop(out io.Writer, a execution.AutoStopResult, l *i18n.Localizer) {
    switch {
    case a.Status == "skipped":
        fmt.Fprintln(out, l.Text("run_auto_stop_skipped", map[string]any{"Target": a.Target, "Code": a.Error}))
    case a.Error != "":
        fmt.Fprintln(out, l.Text("run_auto_stop_failed", map[string]any{"Target": a.Target, "Code": a.Error}))
    case a.Method == "cloud_api":
        fmt.Fprintln(out, l.Text("run_auto_stop_cloud_api", map[string]any{"Target": a.Target, "ID": a.Instance, "Request": a.RequestID}))
    case a.Method == "remote_shutdown":
        fmt.Fprintln(out, l.Text("run_auto_stop_remote", map[string]any{"Target": a.Target}))
    }
}

// A failed source transfer needs a local fix. Never reconstruct a private
// launch command or suggest querying the same preparation to learn its cause.
func (p *presenter) runSyncFailure(v execution.View, failure *errorView) ([]nextAction, error) {
    message := "run_sync_not_launched"
    if v.QueueRequestID != "" {
        message = "run_sync_not_enqueued"
    }
    failure.Message = p.locale.Text(message, map[string]any{"Value": failure.Message})
    if v.JobKey != "" {
        note := p.locale.Text("run_sync_key_claimed", map[string]any{"Value": v.JobKey, "ID": v.ID})
        failure.Hint = strings.TrimSpace(failure.Hint + " " + note)
    }
    if v.QueueRequestID == "" {
        return nil, nil
    }
    stop, err := newNextAction("cancel_preparation", []string{"loaf", "stop", v.ID}, true)
    if err != nil {
        return nil, err
    }
    return []nextAction{stop}, nil
}

// runNextActions gives humans and Agents the same explicit-ID continuation.
// Availability is separate from execution status: a successful but reclaimed
// task must not suggest pulling files that are no longer there.
func runNextActions(v execution.View, outsideProject bool) ([]nextAction, error) {
    if v.ID == "" || v.CleanedAt != nil || v.CleanupPending || v.QueueCanceled() {
        return nil, nil
    }
    var shutdown []nextAction
    if !outsideProject && v.Submission != "uncertain" && v.Ref.Connection.Cloud != nil && v.AutoStop == nil && v.QueryError == "" && wire.AutoStopEligible(v.Status, v.Reason) {
        next, err := newNextAction("stop_instance", []string{"loaf", "cloud", "stop", "--run", v.ID}, true)
        if err != nil {
            return nil, err
        }
        shutdown = append(shutdown, next)
    }
    kind, argv := "status", []string{"loaf", "status", v.ID}
    if v.QueryError == "PROJECT_MISMATCH" {
        argv = append(argv, "--local")
    } else if v.Submission == "uncertain" || v.Submission == "preparing" && v.QueueRequestID != "" && v.Queue == nil {
        kind = "query"
    } else if v.Status == "queued" || (v.QueueState() != "" && v.QueueState() != "preparing" && v.Status == "unknown") {
        kind, argv = "wait_run", []string{"loaf", "wait", v.ID}
    } else if v.Submission == "preparing" {
        argv = append(argv, "--local")
    } else if v.QueryError != "" || v.Status == "unknown" {
        kind = "query"
    } else if v.Status == "succeeded" {
        if v.Pull != nil && len(v.Pull.MissingPaths) == 0 {
            return shutdown, nil
        }
        kind, argv = "pull", []string{"loaf", "pull", v.ID}
        if outsideProject {
            argv = append(argv, "--into", "./loaf-results")
        }
    } else if v.Status == "failed" || v.Status == "stopped" || v.Status == "lost" {
        kind, argv = "logs", []string{"loaf", "logs", v.ID}
    }
    next, err := newNextAction(kind, argv, false)
    if err != nil {
        return nil, err
    }
    actions := []nextAction{next}
    if kind == "status" && v.Submission != "preparing" && v.QueryError == "" {
        follow, err := newNextAction("follow", []string{"loaf", "logs", v.ID, "-f"}, false)
        if err != nil {
            return nil, err
        }
        actions = append(actions, follow)
    }
    return append(actions, shutdown...), nil
}

// printRunRow keeps navigation compact without hiding errors or dated facts.
func printRunRow(out io.Writer, v execution.View, l *i18n.Localizer) {
    fmt.Fprintf(out, "%s  %s  %s", v.ID, v.Target, localizedRunState(v.Status, l))
    if v.Name != "" {
        fmt.Fprintf(out, "  %q", v.Name)
    }
    printRunDuration(out, v, l)
    fmt.Fprintln(out)
    if !v.CreatedAt.IsZero() {
        fmt.Fprintln(out, "  "+v.CreatedAt.Format(time.RFC3339))
    }
    if v.Phase != "" {
        fmt.Fprintln(out, "  "+localizedRunPhase(v.Phase, l))
    }
    if v.Reason != "" {
        fmt.Fprintln(out, "  "+localizedRunReason(v.Reason, l))
    }
    if v.Submission == "uncertain" {
        fmt.Fprintln(out, "  "+l.Text("run_submission_uncertain"))
    }
    if v.QueryError != "" {
        fmt.Fprintln(out, "  "+l.Text("run_query")+": "+v.QueryError)
    }
    if v.StateError != "" {
        fmt.Fprintln(out, "  "+l.Text("run_state_save_failed", map[string]any{"Code": v.StateError}))
    }
    if v.LastObservation != nil {
        fmt.Fprintln(out, l.Text("last_observation", map[string]any{"Value": localizedRunState(v.LastObservation.Status, l), "Code": localizedRunPhase(v.LastObservation.Phase, l), "Stage": v.LastObservation.ObservedAt.Format(time.RFC3339)}))
    }
    if v.LastQueryFailure != nil {
        fmt.Fprintln(out, l.Text("last_query_failure", map[string]any{"Code": v.LastQueryFailure.Code, "Stage": v.LastQueryFailure.Stage, "Value": v.LastQueryFailure.ObservedAt.Format(time.RFC3339)}))
    }
    if v.CleanedAt != nil {
        fmt.Fprintln(out, "  "+l.Text("clean_status_cleaned"))
    } else if v.CleanupPending {
        fmt.Fprintln(out, "  "+l.Text("clean_status_pending"))
    }
}

func localizedRunState(state string, l *i18n.Localizer) string {
    if state == "" {
        return ""
    }
    return l.TextOrFallback("run_status_"+state, state)
}

func localizedRunPhase(phase string, l *i18n.Localizer) string {
    if phase == "" {
        return ""
    }
    return l.TextOrFallback("run_phase_"+phase, phase)
}

func localizedRunReason(reason string, l *i18n.Localizer) string {
    if reason == "" {
        return ""
    }
    return l.TextOrFallback("run_reason_"+reason, reason)
}
