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
    if v.Queue != nil {
        printQueueOrder(out, *v.Queue, l)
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
    if v.QueryError != "" {
        fmt.Fprintf(out, "  %s: %s", l.Text("run_query"), v.QueryError)
    }
    if v.StateError != "" {
        fmt.Fprintf(out, "  %s", l.Text("run_state_save_failed", map[string]any{"Code": v.StateError}))
    }
    fmt.Fprintln(out)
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
        printPull(out, *v.Pull, l, v.Pull.Complete())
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
func (p *presenter) runSyncFailure(v execution.View, failure *errorView) {
    message := "run_sync_not_launched"
    if v.Ref.QueueTargetID != "" {
        message = "run_sync_not_enqueued"
    }
    failure.Message = p.locale.Text(message, map[string]any{"Value": failure.Message})
    if v.JobKey != "" && v.StateError == "" {
        note := p.locale.Text("run_sync_key_released", map[string]any{"Value": v.JobKey})
        failure.Hint = strings.TrimSpace(failure.Hint + " " + note)
    }
}

// Resume observation or retrieval only. Never carry shutdown authority forward.
func (p *presenter) resumeWait(v execution.View) ([]nextAction, error) {
    w := p.wait
    kind, argv := "wait_run", []string{"loaf", "wait", v.ID}
    if v.Status == "succeeded" {
        kind, argv = "pull", []string{"loaf", "pull", v.ID}
    } else {
        if w.Timeout != nil {
            argv = append(argv, "--timeout", w.Timeout.String())
        }
        if w.Pull {
            argv = append(argv, "--pull")
        }
    }
    if w.Into != nil {
        argv = append(argv, "--into="+*w.Into)
    }
    if p.json {
        argv = append(argv, "--json")
    }
    action, err := newNextAction(kind, argv, false)
    if err != nil {
        return nil, err
    }
    return []nextAction{action}, nil
}

// runNextActions gives humans and Agents the same explicit-ID continuation.
// Availability is separate from execution status: a successful but reclaimed
// task must not suggest pulling files that are no longer there.
func (p *presenter) runNextActions(v execution.View, failure *errorView) ([]nextAction, error) {
    if v.ID == "" || v.Reason == "NOT_SUBMITTED" || v.CleanedAt != nil || v.CleanupPending || v.QueueCanceled() {
        return nil, nil
    }
    var shutdown []nextAction
    if !p.outsideProject && p.command != "wait" && v.Submission != "uncertain" && v.Ref.Connection.Cloud != nil && v.AutoStop == nil && v.QueryError == "" && wire.AutoStopEligible(v.Status, v.Reason) {
        next, err := newNextAction("stop_instance", []string{"loaf", "cloud", "stop", "--run", v.ID}, true)
        if err != nil {
            return nil, err
        }
        shutdown = append(shutdown, next)
    }
    kind, argv := "status", []string{"loaf", "status", v.ID}
    if v.QueryError == "PROJECT_MISMATCH" {
        argv = append(argv, "--local")
    } else if failure != nil && v.TimedOut != nil &&
        (*v.TimedOut || v.QueryError != "" || failure.Code == "OBSERVATION_CANCELED" ||
            p.wait.Pull && v.Status == "succeeded" && v.AutoStop == nil && v.StateError == "") {
        return p.resumeWait(v)
    } else if v.Submission == "uncertain" {
        kind = "query"
    } else if v.Status == "queued" || (v.QueueState() != "" && v.Status == "unknown") {
        kind, argv = "wait_run", []string{"loaf", "wait", v.ID}
    } else if v.Submission == "preparing" {
        argv = append(argv, "--local")
    } else if v.QueryError != "" || v.Status == "unknown" {
        kind = "query"
    } else if v.Status == "succeeded" {
        if v.Pull != nil && v.Pull.Complete() {
            return shutdown, nil
        }
        kind, argv = "pull", []string{"loaf", "pull", v.ID}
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
    fmt.Fprintf(out, "%s  %s  %s", v.ID, v.Target, v.CreatedAt.Format(time.RFC3339))
    if v.JobKey != "" {
        fmt.Fprint(out, "  "+v.JobKey)
    }
    if v.Status == "unknown" && v.ObservedAt.IsZero() {
        label := "ps_unobserved"
        if v.Submission == "queued" {
            label = "ps_admitted"
        }
        fmt.Fprint(out, "  "+l.Text(label))
    } else {
        fmt.Fprint(out, "  "+localizedRunState(v.Status, l))
    }
    if v.Phase != "" {
        fmt.Fprint(out, "  "+localizedRunPhase(v.Phase, l))
    }
    fmt.Fprintln(out, lastObserved(v.ObservedAt, l))
    if v.Submission == "uncertain" {
        fmt.Fprintln(out, "  "+l.Text("run_submission_uncertain"))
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

func lastObserved(at time.Time, l *i18n.Localizer) string {
    if at.IsZero() {
        return ""
    }
    return l.Text("last_observation", map[string]any{"Stage": at.Format(time.RFC3339)})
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
