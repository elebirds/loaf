package cli

import (
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "sort"
    "strconv"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/i18n"
)

// cloudFeedback renders concise single-line stderr progress updates for cloud
// acquisition, clone copy, power operations, and binding readiness.
type cloudFeedback struct {
    call      *invocation
    mode      string
    lastStage string
    lastStock string
    lastPoll  int
    lastLine  time.Time
}

func (f *cloudFeedback) emit(e cloud.Event) error {
    c := f.call
    mode := f.mode
    if mode == "none" || mode == "auto" && c.output.json {
        return nil
    }
    if e.At.IsZero() {
        e.At = time.Now().UTC()
    }
    stage := e.Type
    switch stage {
    case "change", "heartbeat":
        stage = "waiting"
    case "poll":
        stage = "waiting"
        if e.Code != "" && e.Code != "NO_STOCK" {
            stage = "retrying"
        }
    }
    if stage == "waiting_gpu" {
        stock := e.Code
        if e.IdleGPUs != nil {
            stock += strconv.Itoa(*e.IdleGPUs)
        }
        if f.lastStage == stage && f.lastStock == stock && e.At.Sub(f.lastLine) < time.Minute {
            return nil
        }
        f.lastStock = stock
    }
    if mode == "json" {
        f.lastStage, f.lastLine = stage, e.At
        return json.NewEncoder(c.output.err).Encode(struct {
            SchemaVersion int    `json:"schema_version"`
            Type          string `json:"type"`
            Operation     string `json:"operation"`
            Stage         string `json:"stage"`
            cloud.Event
        }{1, "progress", strings.TrimPrefix(c.output.command, "cloud "), stage, e})
    }
    now := time.Now()
    changed := stage != f.lastStage || (e.PollCount > 0 && e.PollCount != f.lastPoll)
    if !changed && now.Sub(f.lastLine) < 15*time.Second {
        return nil
    }
    l := c.output.locale
    parts := []string{fmt.Sprintf("[%s] %s", e.At.Local().Format("15:04:05"), l.TextOrFallback("cloud_ui_stage_"+stage, stage))}
    if e.Target != "" {
        parts = append(parts, e.Target)
    }
    if e.GPUModel != "" {
        parts = append(parts, e.GPUModel)
    }
    if e.Instance != nil && e.Instance.ID != "" {
        parts = append(parts, e.Instance.ID)
    } else if e.RequestID != "" {
        parts = append(parts, e.RequestID)
    }
    if e.Code == "FAST_REJECT_COOLDOWN" {
        parts = append(parts, l.Text("cloud_colab_fast_reject_cooldown"))
    }
    if e.KeepAlive != nil && e.KeepAlive.Kernels != nil {
        parts = append(parts, formatKernelSummary(l, e.KeepAlive.Kernels))
    }
    if stage == "waiting_gpu" {
        if e.Code == "READ_RETRY" {
            parts = append(parts, l.Text("cloud_wait_read"))
        } else if e.IdleGPUs != nil && *e.IdleGPUs < e.RequiredGPUs {
            parts = append(parts, l.Text("cloud_gpu_stock", map[string]any{"Count": *e.IdleGPUs, "Value": e.RequiredGPUs}))
        } else {
            parts = append(parts, l.Text("cloud_no_stock"))
        }
        if e.NextCheckAt != nil {
            parts = append(parts, l.Text("cloud_gpu_elapsed", map[string]any{"Elapsed": (time.Duration(e.ElapsedMS) * time.Millisecond).Round(time.Second), "Next": e.NextCheckAt.Sub(e.At).Round(time.Second)}))
        }
    } else if e.PollCount > 0 {
        parts = append(parts, l.Text("cloud_ui_poll", map[string]any{"Count": e.PollCount, "Value": e.Attempts}))
    }
    if e.ProbeAttempts > 0 {
        parts = append(parts, l.Text("cloud_probe_count", map[string]any{"Count": e.ProbeAttempts}))
    }
    if e.FailureKind != "" && e.FailureKind != "operation_failed" {
        parts = append(parts, l.TextOrFallback("cloud_failure_"+e.FailureKind, e.FailureKind))
    }
    f.lastStage, f.lastPoll, f.lastLine = stage, e.PollCount, now
    _, err := fmt.Fprintln(c.output.err, strings.Join(parts, " · "))
    return err
}

func cloudProductLabel(l *i18n.Localizer, product string) string {
    if product == "standard" || product == "pro" || product == "api" || product == "tun" {
        return l.TextOrFallback("cloud_ui_product_"+product, product)
    }
    return product
}

func formatKernelSummary(l *i18n.Localizer, k *cloud.KernelSummary) string {
    if k == nil {
        return ""
    }
    out := l.Text("cloud_colab_kernels", map[string]any{"Count": k.Count, "Busy": k.BusyCount, "Connections": k.Connections})
    if k.LastActivity != nil {
        out += " · " + l.Text("cloud_colab_kernel_last", map[string]any{"Value": k.LastActivity.Format(time.RFC3339)})
    }
    return out
}

func cloudScopeLine(l *i18n.Localizer, account, product, target string) string {
    parts := []string{}
    for _, s := range []string{target, account, cloudProductLabel(l, product)} {
        if s != "" {
            parts = append(parts, s)
        }
    }
    return strings.Join(parts, " · ")
}

func cloudGPUSpec(l *i18n.Localizer, model string, count int) string {
    if count <= 0 {
        return model
    }
    if model == "" {
        return l.Text("cloud_instance_gpu_count", map[string]any{"Count": count})
    }
    return fmt.Sprintf("%s × %d", model, count)
}

func cloudPlanSummaryLines(l *i18n.Localizer, p cloud.Plan, regionCatalog []cloud.CatalogItem) []string {
    lines := []string{}
    add := func(id, value string) {
        lines = append(lines, fmt.Sprintf("  %s: %s", l.Text("cloud_ui_label_"+id), value))
    }
    if cloud.ProviderForProduct(p.Product) == "colab" {
        if p.Colab.Variant == "cpu" {
            add("gpu", "CPU (0 CCU/h)")
        } else if len(p.Requirements.Pool) > 0 {
            add("pool", strings.Join(cloudPoolStrings(p.Requirements.Pool), ", "))
        } else if len(p.Requirements.GPUModels) > 0 {
            add("gpu", strings.Join(p.Requirements.GPUModels, " / "))
        }
        shape := "standard"
        if p.Colab.HighMem {
            shape = "highmem"
        }
        add("shape", shape)
        if p.Colab.MinCCUBalance != nil {
            add("min_ccu", fmt.Sprintf("%.2f CCU", *p.Colab.MinCCUBalance))
        }
        add("wait", stockWaitLabel(l, p.WaitTimeout))
        add("poll", p.PollInterval)
        return lines
    }
    models := strings.Join(p.Requirements.GPUModels, " / ")
    if models == "" {
        models = l.Text("cloud_ui_any_gpu")
    }
    add("gpu", fmt.Sprintf("%s × %d", models, p.Requirements.GPUCount))
    if len(p.Requirements.Pool) > 0 {
        add("pool", strings.Join(cloudPoolStrings(p.Requirements.Pool), ", "))
    }
    if p.OfferID != "" {
        add("offer", p.OfferID)
    }
    regions := cloudRegionSummary(regionCatalog, p.Requirements.Regions)
    if regions == "" && p.Product == "standard" {
        regions = l.Text("cloud_ui_public_regions")
    } else if regions == "" {
        regions = l.Text("cloud_ui_any_region")
    }
    add("region", regions)
    price := l.Text("cloud_price_unknown")
    if cap := p.Requirements.MaxComputeHourlyPrice; cap != nil {
        price = l.Text("cloud_ui_hourly_cap", map[string]any{"Value": cap.Amount})
    }
    add("budget", price)
    if cap := p.Requirements.MaxStorageDailyPrice; cap != nil {
        add("storage_price", l.Text("cloud_ui_daily_cap", map[string]any{"Value": cap.Amount}))
    }
    image := p.AutoDL.Name
    if image == "" {
        image = p.AutoDL.Image
        if p.AutoDL.PrivateImageUUID != "" {
            image = p.AutoDL.PrivateImageUUID
        }
    }
    if p.Clone != nil {
        image = p.Clone.Image
        add("source", p.Clone.Instance.ID)
    }
    if image != "" {
        add("image", image)
    }
    if p.Shutdown != nil {
        lines = append(lines, timerPlan(l, p.Shutdown))
    }
    if p.DataDiskGB > 0 {
        add("disk", l.Text("cloud_disk_total", map[string]any{"Value": p.DataDiskGB}))
    } else if p.AutoDL.ExpandDataDiskGB > 0 {
        add("disk", l.Text("cloud_ui_data_disk", map[string]any{"Count": p.AutoDL.ExpandDataDiskGB}))
    }
    if p.AutoDL.ExpandSystemDiskGB > 0 {
        add("disk", l.Text("cloud_ui_system_disk", map[string]any{"Count": p.AutoDL.ExpandSystemDiskGB}))
    }
    add("wait", stockWaitLabel(l, p.WaitTimeout))
    return lines
}

func stockWaitLabel(l *i18n.Localizer, wait string) string {
    switch wait {
    case cloud.WaitForever:
        return l.Text("cloud_ui_wait_continuous")
    case "0s":
        return l.Text("cloud_ui_wait_once")
    default:
        return wait
    }
}

func printProviderDiagnostic(out io.Writer, d cloud.ProviderDiagnostic, l *i18n.Localizer) {
    if d == (cloud.ProviderDiagnostic{}) {
        return
    }
    parts := []string{l.Text("cloud_provider_error")}
    if d.HTTPStatus != 0 {
        parts = append(parts, fmt.Sprintf("HTTP %d", d.HTTPStatus))
    }
    for _, text := range []string{d.ProviderCode, d.ProviderMessage} {
        if text == "" {
            continue
        }
        if !displayableCommandWord(text) {
            text = strconv.Quote(text)
        }
        parts = append(parts, text)
    }
    fmt.Fprintln(out, strings.Join(parts, " · "))
}

// finishCloud renders concise human results for mutating cloud lifecycle calls.
func (p *presenter) finishCloud(data any, e *errorView) (bool, error) {
    switch p.command {
    case "cloud acquire", "cloud bind", "cloud start", "cloud stop", "cloud release", "cloud reconcile", "cloud resize", "cloud restart":
    default:
        return false, nil
    }
    l := p.locale
    var receipt *cloud.Receipt
    var ref *cloud.Ref
    var sourceRelease *cloud.Receipt
    target, cloneStatus := "", ""
    ready, known, sshKeyAuthorized := false, false, false
    var actionErr error
    displayAction := func(action nextAction) string {
        display, err := commandDisplay(action.Command)
        if err != nil {
            actionErr = errors.Join(actionErr, err)
            return p.error(err).Message
        }
        return display
    }
    switch r := data.(type) {
    case cloud.Plan:
        if e == nil {
            return false, nil
        }
        title := e.Message
        body := e.Hint
        if p.cloudDeclined {
            title = l.Text("cloud_ui_cancelled")
            body = l.Text("cloud_ui_not_sent")
        }
        var b strings.Builder
        fmt.Fprintln(&b, title)
        printProviderDiagnostic(&b, e.ProviderDiagnostic, l)
        if p.cloudContext != nil {
            if scope := cloudScopeLine(l, p.cloudContext.Account, r.Product, p.cloudContext.Target); scope != "" {
                fmt.Fprintln(&b, scope)
            }
        }
        if body != "" {
            fmt.Fprintln(&b, body)
        }
        if len(p.nextActions) > 0 {
            fmt.Fprintf(&b, "\n%s\n%s\n", l.Text("cloud_ui_next"), displayAction(p.nextActions[0]))
        }
        if _, err := io.WriteString(p.out, b.String()); err != nil {
            p.writeErr = err
        }
        return true, actionErr
    case client.CloudBinding:
        target, ready, cloneStatus = r.Target, r.Status == "ready", r.CloneDataStatus
        sshKeyAuthorized = ready && r.SSHKeyAuthorized
        known = ready || r.Request != nil && r.Request.Instance != nil
        if r.Instance.ID != "" {
            ref = &r.Instance
        }
        receipt = r.Request
        sourceRelease = r.SourceRelease
    case client.CloudAcquisition:
        receipt = &r.Receipt
        ref = r.Instance
        known = ref != nil
    case cloud.Receipt:
        receipt = &r
        ref = r.Instance
        known = ref != nil
    default:
        return false, nil
    }
    if receipt != nil && target == "" {
        target = receipt.Target
    }
    account, product := "", ""
    if ref != nil {
        account, product = ref.Account, ref.Product
    }
    if receipt != nil && account == "" {
        account, product = receipt.Account, receipt.Plan.Product
    }
    operation := ""
    if receipt != nil {
        operation = receipt.Operation
        if operation == "" && (p.command == "cloud start" || p.command == "cloud stop" || p.command == "cloud release") {
            operation = strings.TrimPrefix(p.command, "cloud ")
        }
    }
    title, body := "", ""
    switch {
    case receipt != nil && (operation == "restart" || operation == "schedule"):
        title = l.Text("cloud_"+operation+"_result", map[string]any{"Value": l.TextOrFallback("cloud_status_"+receipt.Status, receipt.Status)})
        if e != nil {
            title = e.Message
        }
        if p.cloudDeclined {
            title = l.Text("cloud_ui_cancelled")
        }
    case e != nil && e.Stage == "save_acquisition":
        title = e.Message
        body = l.Text("cloud_ui_billing_active")
    case p.command == "cloud reconcile" && receipt != nil && receipt.Status == "created" && e == nil:
        title = l.Text("cloud_status_created")
    case receipt != nil && operation == "acquire" && receipt.Shutdown != nil && receipt.Shutdown.Status != "completed" && e != nil:
        title = e.Message
        body = l.Text("cloud_ui_billing_active")
    case receipt != nil && operation == "resize":
        if e != nil {
            title = e.Message
        } else {
            title = l.TextOrFallback("cloud_resize_"+receipt.Status, receipt.Status)
        }
        if receipt.Disk != nil {
            disk := *receipt.Disk
            if receipt.Restart != nil {
                disk.RestartRequired = false
                if e != nil {
                    title = l.Text("cloud_restart_partial") + " " + e.Message
                }
            }
            body = diskSummary(l, disk)
        }
        if p.cloudDeclined {
            title = l.Text("cloud_ui_cancelled")
            body = l.Text("cloud_ui_not_sent")
        }
    case ready:
        title = l.Text("cloud_ui_result_ready", map[string]any{"Target": target})
        if e != nil {
            title = l.Text("cloud_ui_result_ready_partial", map[string]any{"Target": target})
            body = e.Message
        }
    case receipt != nil && (operation == "start" || operation == "stop" || operation == "release"):
        state := receipt.Status
        if state == "no_stock" && e != nil {
            title = e.Message
            break
        }
        if state == "" && e != nil {
            title = e.Message
            break
        }
        if state != "completed" && state != "accepted" && state != "rejected" {
            state = "unconfirmed"
        }
        title = l.Text("cloud_ui_result_" + operation + "_" + state)
        if state == "accepted" {
            body = l.Text("cloud_ui_power_observe")
        }
        if e != nil {
            body = e.Message
        }
    case receipt != nil && receipt.Status == "not_created" && e == nil:
        title = l.Text("cloud_ui_result_not_created")
    case receipt != nil && receipt.Status == "released":
        title = l.TextOrFallback("cloud_status_"+receipt.Status, receipt.Status)
        if e != nil {
            body = e.Message
        }
    case receipt != nil && (receipt.Status == "uncertain" || receipt.Status == "intent"):
        title = l.Text("cloud_ui_result_uncertain")
        if e != nil && e.Code == "CLOUD_UNCONFIRMED" {
            title = e.Message
        }
        body = l.Text("cloud_ui_check_console")
    case ref != nil:
        title = l.Text("cloud_ui_result_bind")
        body = l.Text("cloud_ui_connect_recovery")
        if known {
            title = l.Text("cloud_ui_result_connect")
        }
        if cloneStatus == "copying" {
            title = l.Text("cloud_ui_result_copying")
            body = l.Text("cloud_ui_copy_recovery")
        }
        if cloneStatus == "failed" {
            title = l.Text("cloud_ui_result_copy_failed")
            body = l.Text("cloud_ui_copy_failed_recovery")
        }
        if e != nil && e.Code != "CLOUD_NOT_READY" && e.Code != "CLONE_FAILED" {
            body = e.Message
        }
        if known {
            body += "\n" + l.Text("cloud_ui_billing_active")
        }
    default:
        if e == nil {
            return false, nil
        }
        title = e.Message
    }
    if title == "" {
        return false, nil
    }
    var b strings.Builder
    fmt.Fprintln(&b, title)
    if e != nil {
        printProviderDiagnostic(&b, e.ProviderDiagnostic, l)
    }
    if scope := cloudScopeLine(l, account, product, target); scope != "" {
        fmt.Fprintln(&b, scope)
    }
    if ref != nil {
        fmt.Fprintf(&b, "  %s: %s\n", l.Text("cloud_ui_label_instance"), ref.ID)
    }
    if receipt != nil && receipt.RunID != "" && ref != nil {
        fmt.Fprintln(&b, l.Text("cloud_run_origin", map[string]any{"ID": receipt.RunID, "Value": ref.ID}))
    }
    if receipt != nil && receipt.ID != "" && (ref == nil || e != nil || operation == "resize" || operation == "schedule" || operation == "restart") {
        fmt.Fprintf(&b, "  %s: %s\n", l.Text("cloud_ui_label_request"), receipt.ID)
    }
    if body != "" {
        fmt.Fprintln(&b, body)
    }
    if receipt != nil && !p.cloudDeclined {
        if receipt.Shutdown != nil {
            timer := *receipt.Shutdown
            if operation == "schedule" {
                timer.Status = receipt.Status
            }
            fmt.Fprintln(&b, timerResult(l, timer))
        } else if receipt.Plan.Shutdown != nil && (receipt.Status == "accepted" || receipt.Status == "uncertain" || receipt.Status == "created") {
            fmt.Fprintln(&b, l.Text("cloud_timer_warning"))
        }
        if next := receipt.Restart; next != nil && operation == "resize" {
            fmt.Fprintln(&b, l.Text("cloud_restart_result", map[string]any{"Value": l.TextOrFallback("cloud_status_"+next.Status, next.Status)}), next.RequestID)
        }
    }
    if sshKeyAuthorized {
        fmt.Fprintln(&b, l.Text("cloud_ssh_key_authorized"))
    }
    if sourceRelease != nil && sourceRelease.Instance != nil && sourceRelease.Status == "completed" {
        fmt.Fprintln(&b, l.Text("cloud_source_released", map[string]any{"ID": sourceRelease.Instance.ID}))
    }
    if e != nil && e.Detail != "" {
        fmt.Fprintln(&b, e.Detail)
    }
    for _, a := range p.nextActions {
        label := "cloud_ui_next"
        switch a.Kind {
        case "resume_binding":
            label = "cloud_ui_resume"
        case "inspect_request":
            label = "cloud_ui_inspect"
        case "select_machine":
            label = "cloud_ui_use"
        }
        fmt.Fprintf(&b, "\n%s\n%s\n", l.Text(label), displayAction(a))
    }
    if e != nil && e.Hint != "" && !(known && (e.Code == "CLOUD_NOT_READY" || e.Code == "CLONE_FAILED")) && (receipt == nil || receipt.Status != "intent" && receipt.Status != "uncertain") {
        fmt.Fprintf(&b, "\n%s\n", e.Hint)
    }
    if _, err := io.WriteString(p.out, b.String()); err != nil {
        p.writeErr = err
    }
    return true, actionErr
}

func printCloud(out io.Writer, data any, l *i18n.Localizer) bool {
    switch r := data.(type) {
    case client.CloudPreview:
        fmt.Fprintf(out, "%s/%s  %s  %s\n", r.Account, r.Plan.Product, r.AuthMode, r.Target)
        printCloud(out, r.Plan, l)
        if r.CloneSource != nil {
            printCloud(out, *r.CloneSource, l)
        }
        if len(r.Inherited) > 0 {
            fmt.Fprintln(out, l.Text("cloud_plan_inherited", map[string]any{"Value": strings.Join(r.Inherited, ", ")}))
        }
        fmt.Fprintln(out, l.Text("cloud_plan_source"))
        keys := make([]string, 0, len(r.Sources))
        for k := range r.Sources {
            keys = append(keys, k)
        }
        sort.Strings(keys)
        for _, k := range keys {
            fmt.Fprintf(out, "  %s: %s\n", k, r.Sources[k])
        }
        fmt.Fprintln(out, l.Text("cloud_plan_pending", map[string]any{"Value": strings.Join(r.PendingChecks, ", ")}))
    case cloud.CatalogPage:
        fmt.Fprintf(out, "%s/%s  %s\n", r.Account, r.Product, r.Category)
        for _, item := range r.Items {
            fmt.Fprintf(out, "%s  %s\n", item.Name, item.ID)
        }
        fmt.Fprintln(out, l.Text("cloud_coverage", map[string]any{"Count": r.Examined, "Value": r.Complete}))
    case cloudProfilesResult:
        for _, row := range r.Profiles {
            source := l.Text("cloud_profile_source_user")
            if row.Project {
                source = l.Text("cloud_profile_source_project")
                if row.User {
                    source += " · " + l.Text("cloud_profile_user_overridden")
                }
            }
            fmt.Fprintln(out, row.Name, "·", source)
            if row.Plan != nil {
                printCloud(out, *row.Plan, l)
            }
            keys := make([]string, 0, len(row.Sources))
            for key := range row.Sources {
                keys = append(keys, key)
            }
            sort.Strings(keys)
            for _, key := range keys {
                fmt.Fprintf(out, "  %s: %s\n", key, row.Sources[key])
            }
        }
    case client.LoginResult:
        fmt.Fprintln(out, l.Text("cloud_login_done", map[string]any{"Account": r.Account, "Username": r.Identity.Username}))
    case client.LogoutResult:
        fmt.Fprintln(out, l.Text("cloud_logout_done", map[string]any{"Account": r.Account}))
    case client.CloudAccounts:
        names := make([]string, 0, len(r.Accounts))
        for name := range r.Accounts {
            names = append(names, name)
        }
        sort.Strings(names)
        for _, name := range names {
            a := r.Accounts[name]
            mark := ""
            if r.Default == name {
                mark = " *"
            }
            location := a.Credential.Env
            if location == "" && a.Credential.Key != "" {
                location = a.Credential.Store + ":" + a.Credential.Key
            } else if location == "" {
                location = a.Credential.Mode
            }
            extra := ""
            if a.QuotaProject != "" {
                extra = "  project=" + a.QuotaProject
            }
            fmt.Fprintf(out, "%s%s  %s/%s  %s  %s%s\n", name, mark, a.Provider, a.DefaultProduct, a.Credential.Mode, location, extra)
        }
        if len(names) == 0 {
            fmt.Fprintln(out, l.Text("cloud_accounts_empty"))
        }
    case cloud.Page:
        for _, v := range r.Instances {
            printCloud(out, v, l)
        }
        fmt.Fprintln(out, l.Text("cloud_coverage", map[string]any{"Count": r.Examined, "Value": r.Complete}))
    case cloud.Instance:
        parts := []string{r.Ref.ID, r.Ref.Account + "/" + r.Ref.Product}
        if r.Name != "" {
            parts = append(parts, strconv.Quote(r.Name))
        }
        if r.Status != "" {
            parts = append(parts, l.TextOrFallback("cloud_status_"+r.Status, r.Status))
        }
        if r.Region != "" {
            parts = append(parts, r.Region)
        }
        if gpu := cloudGPUSpec(l, safeToken(r.GPUModel), r.GPUCount); gpu != "" {
            parts = append(parts, gpu)
        }
        if price := r.HourlyPrice; price != nil && price.Amount != "" && price.Currency != "" {
            parts = append(parts, price.Amount+" "+price.Currency+"/h")
        }
        if payMode := safeToken(r.PayMode); payMode != "" {
            parts = append(parts, l.Text("cloud_instance_pay_mode", map[string]any{"Mode": payMode}))
        }
        if r.IdleGPUs != nil {
            count := strconv.Itoa(*r.IdleGPUs)
            if r.TotalGPUs != nil {
                count += "/" + strconv.Itoa(*r.TotalGPUs)
            }
            parts = append(parts, l.Text("cloud_host_idle", map[string]any{"Value": count}))
        }
        if r.DataDiskGB != nil {
            parts = append(parts, l.Text("cloud_disk_total", map[string]any{"Value": *r.DataDiskGB}))
        }
        if r.ExpandableGB != nil {
            parts = append(parts, l.Text("cloud_disk_available", map[string]any{"Value": *r.ExpandableGB}))
        }
        if r.PaidDataDiskGB != nil && *r.PaidDataDiskGB > 0 {
            price := l.Text("cloud_disk_unknown")
            if r.StorageDailyPrice != nil {
                price = r.StorageDailyPrice.Amount + " CNY/d"
            }
            parts = append(parts, l.Text("cloud_disk_paid", map[string]any{"Count": *r.PaidDataDiskGB, "Price": price}))
            if r.Status == "stopped" && r.PayMode == "payg" {
                parts = append(parts, l.Text("cloud_disk_billing"))
            }
        }
        for _, item := range []struct {
            date  *time.Time
            label string
            soon  bool
        }{{r.ReleaseAt, "cloud_release_date", r.ReleaseSoon}, {r.RentDeadline, "cloud_rent_deadline", r.RetiringSoon}} {
            if item.date == nil {
                continue
            }
            label := item.label
            if label == "cloud_release_date" && r.ReleaseEstimated {
                label = "cloud_release_estimate"
            }
            day := l.Text(label, map[string]any{"Value": item.date.Format(time.RFC3339)})
            if item.soon {
                day = l.Text("cloud_deadline_warn", map[string]any{"Value": day})
            }
            parts = append(parts, day)
        }
        if r.ShutdownAt != nil {
            parts = append(parts, l.Text("cloud_timer_label", map[string]any{"Value": r.ShutdownAt.Format(time.RFC3339)}))
            if left := r.ShutdownRemainingSeconds; left != nil && *left <= int64((1<<63-1)/time.Second) {
                parts = append(parts, l.Text("cloud_timer_left", map[string]any{"Value": (time.Duration(*left) * time.Second).String()}))
            }
            if cost := r.EstimatedComputeCost; cost != nil {
                parts = append(parts, l.Text("cloud_timer_cost", map[string]any{"Price": cost.Amount}))
            }
        } else if r.ShutdownKnown && r.Status == "running" {
            parts = append(parts, l.Text("cloud_timer_disabled"))
        }
        if r.NoGPU {
            parts = append(parts, l.Text("cloud_instance_no_gpu"))
        }
        if r.MachineShape != "" {
            parts = append(parts, r.MachineShape)
        }
        fmt.Fprintln(out, strings.Join(parts, "  "))
        if len(r.Aliases) > 0 {
            fmt.Fprintln(out, strings.Join(r.Aliases, ", "))
        }
        if r.ProxyURL != "" {
            line := "proxy: " + r.ProxyURL
            if r.ProxyExpiresAt != nil {
                line += " (expires " + r.ProxyExpiresAt.Format(time.RFC3339) + ")"
            }
            fmt.Fprintln(out, line)
        }
        if r.Kernels != nil {
            fmt.Fprintln(out, formatKernelSummary(l, r.Kernels))
        }
        if r.CloneDataStatus != "" {
            fmt.Fprintln(out, l.TextOrFallback("cloud_clone_data_"+r.CloneDataStatus, r.CloneDataStatus))
        }
    case cloud.Ref:
        fmt.Fprintf(out, "%s  %s/%s\n", r.ID, r.Account, r.Product)
    case client.CloudCredentials:
        printCloud(out, r.Instance, l)
        if r.Proxy != nil {
            fmt.Fprintf(out, "proxy: %s\n", r.Proxy.URL)
            if r.Proxy.ExpiresAt != nil {
                fmt.Fprintf(out, "expires: %s\n", r.Proxy.ExpiresAt.Format(time.RFC3339))
            }
            if r.ProxyToken != nil {
                fmt.Fprintln(out, *r.ProxyToken)
            }
            break
        }
        if r.Connection != nil {
            fmt.Fprintf(out, "ssh -p %d %s@%s\n", r.Connection.Port, r.Connection.User, r.Connection.Host)
        }
        if r.Password != nil {
            fmt.Fprintln(out, *r.Password)
        }
    case cloud.KeepAliveSummary:
        printCloud(out, r.Instance, l)
        fmt.Fprintln(out, l.Text("cloud_keepalive_done", map[string]any{
            "Count":   r.Pings,
            "Reason":  l.TextOrFallback("cloud_keepalive_reason_"+r.Reason, r.Reason),
            "Elapsed": (time.Duration(r.ElapsedMS) * time.Millisecond).Round(time.Second),
        }))
        if r.Last != nil && r.Last.Kernels != nil {
            fmt.Fprintln(out, formatKernelSummary(l, r.Last.Kernels))
        }
        if r.ReleaseReceipt != nil {
            printCloud(out, *r.ReleaseReceipt, l)
        }
    case cloud.Receipt:
        if r.Shutdown != nil {
            fmt.Fprintln(out, timerChange(l, *r.Shutdown))
        }
        if r.Restart != nil {
            fmt.Fprintln(out, restartSummary(l, *r.Restart))
        }
        if r.Disk != nil {
            fmt.Fprintln(out, diskSummary(l, *r.Disk))
        }
        if r.ID != "" {
            fmt.Fprintf(out, "%s  %s  %s\n", r.ID, r.Operation, l.TextOrFallback("cloud_status_"+r.Status, r.Status))
        }
        printProviderDiagnostic(out, r.ProviderDiagnostic, l)
        if r.Instance != nil {
            printCloud(out, *r.Instance, l)
        }
    case client.CloudAcquisition:
        printCloud(out, r.Receipt, l)
        if r.Observation != nil {
            printCloud(out, *r.Observation, l)
        }
    case client.CloudReceipts:
        for _, v := range r.Requests {
            printCloud(out, v, l)
        }
        if len(r.Requests) == 0 {
            fmt.Fprintln(out, l.Text("cloud_requests_empty"))
        }
    case cloud.Plan:
        if cloud.ProviderForProduct(r.Product) == "colab" {
            for _, line := range cloudPlanSummaryLines(l, r, nil) {
                fmt.Fprintln(out, strings.TrimSpace(line))
            }
            fmt.Fprintln(out, l.Text("cloud_colab_billing_warning"))
            break
        }
        req := r.Requirements
        price := l.Text("cloud_price_unknown")
        if req.MaxComputeHourlyPrice != nil {
            price = req.MaxComputeHourlyPrice.Amount + " " + req.MaxComputeHourlyPrice.Currency
        }
        fmt.Fprintln(out, l.Text("cloud_plan_summary", map[string]any{"Count": req.GPUCount, "Value": price, "Mode": stockWaitLabel(l, r.WaitTimeout)}))
        if r.OfferID != "" {
            fmt.Fprintln(out, l.Text("cloud_plan_offer", map[string]any{"ID": r.OfferID}))
        }
        if len(req.GPUModels) > 0 {
            fmt.Fprintln(out, strings.Join(req.GPUModels, ", "))
        }
        if len(req.Pool) > 0 {
            fmt.Fprintln(out, "--pool", strings.Join(cloudPoolStrings(req.Pool), ","))
        }
        if req.GPUVendor != "" {
            fmt.Fprintln(out, "--gpu-vendor", req.GPUVendor)
        }
        if req.MinGPUMemoryGiB > 0 || req.MinCPUs > 0 || req.MinMemoryGiB > 0 || req.MinDiskGiB > 0 {
            fmt.Fprintln(out, l.Text("cloud_plan_resources", map[string]any{"Count": req.MinGPUMemoryGiB, "Total": req.MinCPUs, "Value": req.MinMemoryGiB, "Mode": req.MinDiskGiB}))
        }
        if len(req.Regions) > 0 {
            fmt.Fprintln(out, "--region", strings.Join(req.Regions, ","))
        }
        if r.Clone != nil {
            fmt.Fprintln(out, l.Text("cloud_clone_summary", map[string]any{"ID": r.Clone.Instance.ID, "Region": r.Clone.Region}))
            fmt.Fprintln(out, l.Text("cloud_plan_image", map[string]any{"Value": r.Clone.Image}))
        } else {
            image := r.AutoDL.Image
            if r.AutoDL.PrivateImageUUID != "" {
                image = l.Text("cloud_image_private") + ": " + r.AutoDL.PrivateImageUUID
            }
            if r.AutoDL.Name != "" {
                image = r.AutoDL.Name + " (" + image + ")"
            }
            fmt.Fprintln(out, l.Text("cloud_plan_image", map[string]any{"Value": image}))
        }
        if req.MaxStorageDailyPrice != nil {
            fmt.Fprintln(out, l.Text("cloud_plan_storage", map[string]any{"Value": req.MaxStorageDailyPrice.Amount}))
        }
        if r.AutoDL.GPUSpecID != 0 {
            fmt.Fprintln(out, "--gpu-spec-id", r.AutoDL.GPUSpecID)
        }
        if r.AutoDL.CUDAFrom != 0 {
            fmt.Fprintln(out, "--cuda-from", r.AutoDL.CUDAFrom)
        }
        if r.AutoDL.GPUSpecUUID != "" {
            fmt.Fprintln(out, "--gpu-spec", r.AutoDL.GPUSpecUUID)
        }
        if r.AutoDL.ExpandSystemDiskGB > 0 {
            fmt.Fprintln(out, "--expand-system-disk", r.AutoDL.ExpandSystemDiskGB)
        }
        if r.Shutdown != nil {
            fmt.Fprintln(out, timerPlan(l, r.Shutdown))
        }
        if r.DataDiskGB > 0 {
            fmt.Fprintf(out, "--data-disk %dGB\n", r.DataDiskGB)
        } else if r.AutoDL.ExpandDataDiskGB > 0 {
            fmt.Fprintln(out, "--expand-data-disk", r.AutoDL.ExpandDataDiskGB)
        }
        fmt.Fprintln(out, l.Text("cloud_billing_warning"))
    case cloud.SearchResult:
        printCloud(out, r.Plan, l)
        fmt.Fprintln(out, l.Text("cloud_matches", map[string]any{"Count": len(r.Matches)}))
        for _, offer := range r.Matches {
            price := l.Text("cloud_price_unknown")
            if offer.ComputeHourlyPrice != nil {
                price = offer.ComputeHourlyPrice.Amount + " " + offer.ComputeHourlyPrice.Currency
            }
            fmt.Fprintf(out, "%s  %s  %s  %s\n", offer.ID, offer.Model, offer.Region, price)
            if offer.StorageDailyPrice != nil {
                fmt.Fprintln(out, l.Text("cloud_storage_daily", map[string]any{"Price": offer.StorageDailyPrice.Amount, "Currency": offer.StorageDailyPrice.Currency}))
            }
        }
        reasons := r.RejectedSummary
        if len(reasons) == 0 {
            reasons = map[string]int{}
            for _, row := range r.Rejected {
                for _, reason := range row {
                    reasons[reason]++
                }
            }
        }
        names := make([]string, 0, len(reasons))
        for name := range reasons {
            names = append(names, name)
        }
        sort.Strings(names)
        for _, name := range names {
            fmt.Fprintf(out, "  %s: %d\n", l.TextOrFallback("cloud_reject_"+name, name), reasons[name])
        }
        if !r.ObservedAt.IsZero() {
            fmt.Fprintln(out, l.Text("cloud_observed", map[string]any{"Value": r.ObservedAt.Format("2006-01-02T15:04:05Z07:00")}))
        }
        fmt.Fprintln(out, l.Text("cloud_coverage", map[string]any{"Count": r.Examined, "Value": r.Complete}))
    default:
        return false
    }
    return true
}

func diskSummary(l *i18n.Localizer, q cloud.DiskQuote) string {
    price := q.DailyPrice.Amount
    if q.CurrentPrice != nil {
        price = q.CurrentPrice.Amount + " → " + price
    }
    lines := []string{l.Text("cloud_disk_summary", map[string]any{"From": q.CurrentGB, "To": q.TargetGB, "Free": q.FreeGB, "Paid": q.TargetGB - q.FreeGB, "Price": price, "Max": q.MaxIncreaseGB}), l.Text("cloud_disk_notice")}
    if q.RestartRequired {
        lines = append(lines, l.Text("cloud_disk_restart"))
    }
    return strings.Join(lines, "\n")
}

func timerPlan(l *i18n.Localizer, p *cloud.ShutdownPlan) string {
    if p.At != nil {
        return l.Text("cloud_timer_at", map[string]any{"Value": p.At.Format(time.RFC3339)})
    }
    return l.Text("cloud_timer_after", map[string]any{"Value": p.After})
}

func timerChange(l *i18n.Localizer, r cloud.ShutdownResult) string {
    var parts []string
    if r.Previous != nil {
        parts = append(parts, l.Text("cloud_timer_previous", map[string]any{"Value": r.Previous.Format(time.RFC3339)}))
    }
    if r.At != nil {
        parts = append(parts, l.Text("cloud_timer_at", map[string]any{"Value": r.At.Format(time.RFC3339)}))
    }
    if r.Cancel {
        parts = append(parts, l.Text("cloud_timer_cancel"))
    }
    return strings.Join(parts, " · ")
}

func timerResult(l *i18n.Localizer, r cloud.ShutdownResult) string {
    text := l.Text("cloud_timer_warning")
    if r.Status == "completed" {
        text = timerChange(l, r)
        if r.Cancel {
            text = l.Text("cloud_timer_disabled")
        }
    }
    if r.Status == "not_applied" {
        text = l.Text("cloud_status_not_applied")
    }
    if r.RequestID != "" {
        text += " · " + r.RequestID
    }
    return text
}

func restartSummary(l *i18n.Localizer, r cloud.RestartResult) string {
    price := r.Price.Amount
    if r.CurrentPrice != nil {
        price = r.CurrentPrice.Amount + " → " + price
    }
    return l.Text("cloud_restart_price", map[string]any{"Price": price})
}
