package cli

import (
    "fmt"
    "io"
    "strings"
    "time"
    "unicode"

    "github.com/charmbracelet/x/ansi"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/ssh"
)

func checkState(row checkResult, l *i18n.Localizer) string {
    if row.Error != nil {
        return l.Text("check_step_state_failed")
    }
    if row.Steps["connect"] != "verified" {
        return l.Text("check_step_state_not_checked")
    }
    return l.Text("check_step_state_verified")
}

func checkCoverage(batch checkBatch, l *i18n.Localizer) string {
    return l.Text("ux_b_coverage", map[string]any{"Count": batch.Completed + batch.Failed, "Total": batch.Selected, "Value": batch.Failed, "Matched": batch.Unexamined})
}

func printCheck(out io.Writer, row checkResult, l *i18n.Localizer) {
    fmt.Fprintf(out, "%s — %s\n", row.Target, checkState(row, l))
    if row.Error != nil {
        fmt.Fprintf(out, "%s: %s\n", row.Error.Code, checkFailureSummary(row.Error, l))
    }
    for _, step := range []string{"connect", "authentication", "platform", "runner"} {
        state := row.Steps[step]
        if state == "" {
            state = "not_checked"
        }
        fmt.Fprintf(out, "  %s: %s\n", l.Text("check_step_"+step), l.TextOrFallback("check_step_state_"+state, state))
    }
    var body strings.Builder
    if row.Report.OS != "" {
        fmt.Fprintf(&body, "%s: %s / %s\n", l.Text("platform"), row.Report.OS, checkKnown(row.Report.Arch, l))
    }
    for _, group := range []struct {
        label string
        tools map[string]ssh.Tool
    }{{"local_tools", row.Report.Local}, {"remote_tools", row.Report.Remote}} {
        tools := []string{}
        for _, name := range []string{"ssh", "rsync", "python", "uv", "nvidia-smi", "nvcc"} {
            tool, exists := group.tools[name]
            if exists {
                status := l.Text("ux_b_found")
                if tool.Path == "" {
                    status = l.Text("missing")
                }
                tools = append(tools, name+" ("+status+")")
            }
        }
        if len(tools) > 0 {
            fmt.Fprintf(&body, "%s: %s\n", l.Text(group.label), strings.Join(tools, ", "))
        }
    }
    printCheckResources(&body, client.SummarizeCheckResources(row.Report, row.Health), l)
    for _, issue := range row.Report.Issues {
        fmt.Fprintln(&body, "• "+l.TextOrFallback(issue, issue))
    }
    if row.Error != nil {
        fmt.Fprintln(&body, checkRecovery(row.Error, l))
    }
    if text := checkDisplay(strings.TrimSpace(body.String())); text != "" {
        fmt.Fprintln(out, text)
    }
}

func printCheckResources(out io.Writer, summary client.CheckResourceSummary, l *i18n.Localizer) {
    probe := summary.Probe
    if !probe.ObservedAt.IsZero() {
        fmt.Fprintln(out, l.Text("probe_observed", map[string]any{"Value": probe.ObservedAt.Format(time.RFC3339)}))
    }
    fmt.Fprintln(out, l.Text("probe_cpu", map[string]any{"Count": probeValue(probe.CPUCount, l)}))
    fmt.Fprintln(out, l.Text("probe_memory", map[string]any{"Total": probeGiB(probe.MemoryTotalBytes, l), "Bytes": probeGiB(probe.MemoryAvailableBytes, l)}))
    if summary.DiskTotalGiB > 0 {
        fmt.Fprintln(out, l.Text("health_disk", map[string]any{
            "Value": fmt.Sprintf("%.2f", summary.DiskAvailableGiB),
            "Total": fmt.Sprintf("%.2f", summary.DiskTotalGiB),
        }))
    } else if summary.DiskObserved {
        fmt.Fprintf(out, "%s: %.2f GiB\n", l.Text("disk"), summary.DiskAvailableGiB)
    }
    if summary.HasAutoDLTmp {
        fmt.Fprintln(out, l.Text("health_autodl_tmp"))
    }
    for _, gpu := range summary.RunnerGPUs {
        fmt.Fprintln(out, l.Text("health_gpu", map[string]any{
            "Count":   gpu.Index,
            "Name":    gpu.Name,
            "Value":   gpu.MemoryUsedMB,
            "Total":   gpu.MemoryTotalMB,
            "Matched": gpu.Utilization,
            "Pending": gpu.Processes,
        }))
    }
    for _, gpu := range probe.GPUs {
        utilization := l.Text("probe_unknown")
        if gpu.UtilizationPercent != nil {
            utilization = fmt.Sprintf("%.1f", *gpu.UtilizationPercent)
        }
        fmt.Fprintln(out, l.Text("probe_gpu_stats", map[string]any{
            "Count": gpu.Index, "Value": gpu.Model,
            "Bytes": probeGiB(gpu.MemoryUsedBytes, l), "Total": probeGiB(gpu.MemoryTotalBytes, l), "Matched": utilization,
        }))
    }
    if len(probe.GPUs)+len(summary.RunnerGPUs) == 0 {
        fmt.Fprintf(out, "%s: %s\n", l.Text("gpu"), l.Text("probe_unknown"))
    }
    if len(probe.Unavailable) > 0 {
        labels := make([]string, 0, len(probe.Unavailable))
        for _, component := range probe.Unavailable {
            labels = append(labels, l.TextOrFallback("probe_component_"+component, component))
        }
        fmt.Fprintln(out, l.Text("probe_unavailable", map[string]any{"Value": strings.Join(labels, ", ")}))
    }
}

func probeValue(value *int, l *i18n.Localizer) string {
    if value == nil {
        return l.Text("probe_unknown")
    }
    return fmt.Sprint(*value)
}

func probeGiB(value *int64, l *i18n.Localizer) string {
    if value == nil {
        return l.Text("probe_unknown")
    }
    return fmt.Sprintf("%.2f", float64(*value)/(1<<30))
}

func printCheckBatch(out io.Writer, batch checkBatch, l *i18n.Localizer) {
    for _, row := range batch.Checks {
        printCheck(out, row, l)
    }
    fmt.Fprintln(out, checkCoverage(batch, l))
}

func checkDisplay(text string) string {
    return strings.Map(func(r rune) rune {
        if unicode.IsControl(r) && r != '\n' && r != '\t' {
            return '\uFFFD'
        }
        return r
    }, ansi.Strip(text))
}

func checkKnown(value string, l *i18n.Localizer) string {
    if value == "" {
        return l.Text("probe_unknown")
    }
    return value
}

func checkFailureSummary(err *errorView, l *i18n.Localizer) string {
    switch err.FailureReason {
    case "host_key_unknown", "host_key_changed":
        return l.Text("ux_b_" + err.FailureReason)
    }
    kind := err.FailureKind
    if kind == "" {
        kind = "operation_failed"
    }
    return l.TextOrFallback("trace_reason_"+kind, kind)
}

func checkRecovery(err *errorView, l *i18n.Localizer) string {
    reason := err.FailureReason
    if reason != "host_key_unknown" && reason != "host_key_changed" {
        reason = err.FailureKind
    }
    switch reason {
    case "host_key_unknown", "host_key_changed", "host_trust", "authentication", "configuration", "name_resolution", "connection_refused", "remote_prerequisite", "runner":
    case "connection_timeout", "observation_timeout":
        reason = "timeout"
    case "connection_closed", "connection_reset", "private_master_exit", "cloud_transport", "ssh_transport":
        reason = "disconnected"
    case "canceled":
        reason = "canceled"
    default:
        reason = "other"
    }
    hint := l.Text("ux_b_recover_" + reason)
    if err.Code == "EXEC_UNCONFIRMED" {
        hint += "\n" + l.Text("exec_unconfirmed_hint")
    }
    return hint
}
