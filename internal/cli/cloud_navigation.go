package cli

import (
    "errors"
    "strings"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
)

type cloudContext struct {
    Mode       string `json:"mode,omitempty"`
    Operation  string `json:"operation"`
    Account    string `json:"account,omitempty"`
    Product    string `json:"product,omitempty"`
    Target     string `json:"target,omitempty"`
    Stage      string `json:"stage,omitempty"`
    RequestID  string `json:"request_id,omitempty"`
    InstanceID string `json:"instance_id,omitempty"`
}

func (c *invocation) cloudNavigation(path string, data any, err error) error {
    p := c.output
    context := &cloudContext{Operation: strings.TrimPrefix(path, "cloud ")}
    context.Account = c.app.Resources.Settings.Cloud.DefaultAccount
    if a, ok := c.app.Resources.Settings.Cloud.Accounts[context.Account]; ok {
        context.Product = a.DefaultProduct
    }
    if a := c.grammar.Cloud.Account; a != nil {
        context.Account = *a
    }
    if a := c.grammar.Cloud.Product; a != nil {
        context.Product = *a
    }
    if selected := p.cloudContext; selected != nil {
        context.Account, context.Product, context.Target = selected.Account, selected.Product, selected.Target
    }
    setRef := func(ref cloud.Ref) {
        context.Account, context.Product, context.InstanceID = ref.Account, ref.Product, ref.ID
    }
    var receipt *cloud.Receipt
    switch r := data.(type) {
    case cloud.Plan:
        context.Product = r.Product
        if context.Target == "" {
            context.Target = c.grammar.Cloud.Acquire.Name
        }
    case client.CloudAccounts:
        context.Account = r.Default
    case client.CloudBinding:
        context.Target = r.Target
        context.Stage = r.Status
        setRef(r.Instance)
        receipt = r.Request
    case client.CloudAcquisition:
        receipt = &r.Receipt
    case cloud.Receipt:
        receipt = &r
    case cloud.Instance:
        setRef(r.Ref)
        context.Stage = r.Status
    case cloud.Ref:
        setRef(r)
    case cloud.Page:
        context.Account, context.Product = r.Account, r.Product
    case cloud.CatalogPage:
        context.Account, context.Product = r.Account, r.Product
    case client.CloudPreview:
        context.Account, context.Product, context.Target, context.Stage = r.Account, r.Plan.Product, r.Target, "validation"
    case client.LoginResult:
        context.Account = r.Account
        if r.Product != "" {
            context.Product = r.Product
        }
    case cloud.KeepAliveSummary:
        setRef(r.Instance)
        context.Stage = r.Reason
        if r.ReleaseReceipt != nil {
            receipt = r.ReleaseReceipt
        }
    }
    if receipt != nil {
        if receipt.Operation == "acquire" {
            context.Mode = "auto"
            if receipt.Plan.OfferID != "" {
                context.Mode = "select"
            }
        }
        context.RequestID = receipt.ID
        if context.Account == "" {
            context.Account = receipt.Account
        }
        if context.Product == "" {
            context.Product = receipt.Plan.Product
        }
        if context.Target == "" {
            context.Target = receipt.Target
        }
        if context.Stage == "" {
            context.Stage = receipt.Status
        }
        if receipt.Instance != nil {
            setRef(*receipt.Instance)
        }
    }
    p.cloudContext = context
    p.nextActions = nil
    var constructionErr error
    action := func(kind string, confirm bool, args ...string) {
        next, err := newNextAction(kind, append([]string{"loaf"}, args...), confirm)
        if err != nil {
            constructionErr = errors.Join(constructionErr, err)
            return
        }
        p.nextActions = append(p.nextActions, next)
    }
    var f *fault.Error
    if errors.As(err, &f) {
        if blocking, _ := f.Params["BlockingRequestID"].(string); blocking != "" {
            action("inspect_request", false, "cloud", "requests", blocking)
            return constructionErr
        }
    }
    if preview, ok := data.(client.CloudPreview); ok && err == nil {
        in, e := c.acquireInput()
        if e == nil {
            argv := cloudPlanCommand(in, preview)
            action("acquire_with_plan", true, argv[1:]...)
        }
    }
    withDeadline := func(args []string) []string {
        if after := c.grammar.Cloud.Start.ShutdownAfter; after != nil {
            args = append(args, "--shutdown-after", after.String())
        }
        if at := c.grammar.Cloud.Start.ShutdownAt; at != nil {
            args = append(args, "--shutdown-at", *at)
        }
        return args
    }
    if path == "cloud start" && f != nil && f.Code == "NO_STOCK" && !c.grammar.Cloud.Start.NoGPU && context.Product == "standard" {
        args := []string{"cloud", "start"}
        if run := c.grammar.Cloud.Start.Run; run != nil {
            args = append(args, "--run", *run)
        } else {
            args = append(args, c.grammar.Cloud.Start.ID, "--account", context.Account, "--product", context.Product)
        }
        args = append(args, "--wait-gpu", "30m", "--wait", "2m")
        if cap := c.grammar.Cloud.Start.MaxComputeHourlyPrice; cap != nil {
            args = append(args, "--max-compute-hourly-price", *cap)
        }
        action("wait_gpu", true, withDeadline(args)...)
    }
    if path == "cloud stop" && f != nil && f.Code == "RUN_NOT_ELIGIBLE" && c.grammar.Cloud.Stop.Run != nil {
        action("observe_run", false, "status", *c.grammar.Cloud.Stop.Run)
    }
    if receipt != nil && err != nil {
        if receipt.Shutdown != nil && receipt.Shutdown.Status != "completed" && receipt.Instance != nil && receipt.Operation != "schedule" {
            action("observe_instance", false, "cloud", "info", context.InstanceID, "--account", context.Account, "--product", context.Product)
        }
        if timer := receipt.Shutdown; timer != nil && timer.RequestID != "" && timer.Status != "completed" && timer.Status != "rejected" {
            action("reconcile_schedule", false, "cloud", "reconcile", timer.RequestID)
        }
        if restart := receipt.Restart; restart != nil && restart.RequestID != "" && restart.Status != "rejected" {
            action("reconcile_restart", false, "cloud", "reconcile", restart.RequestID)
        }
        if (receipt.Operation == "schedule" || receipt.Operation == "restart") && receipt.ID != "" && (receipt.Status == "accepted" || receipt.Status == "uncertain" || receipt.Status == "intent") {
            action("reconcile_"+receipt.Operation, false, "cloud", "reconcile", receipt.ID)
            return constructionErr
        }
    }
    if context.Stage == "ready" && context.Target != "" {
        if cloud.ProviderForProduct(context.Product) == "colab" {
            action("inspect_credentials", false, "cloud", "credentials", context.Target)
            action("keepalive", false, "cloud", "keepalive", context.Target, "--for", "30m")
        } else {
            action("select_machine", false, "machine", "use", context.Target)
        }
    } else if receipt != nil && receipt.Operation == "resize" && receipt.ID != "" && (receipt.Status == "accepted" || receipt.Status == "uncertain" || receipt.Status == "intent") {
        action("reconcile_resize", false, "cloud", "reconcile", receipt.ID)
    } else if context.RequestID != "" && (err != nil || path == "cloud reconcile" && context.Stage == "created") {
        if fault.Stage(err) == "save_acquisition" && context.InstanceID != "" {
            action("reconcile_acquisition", false, "cloud", "reconcile", context.RequestID, "--instance", context.InstanceID)
        } else if receipt != nil && receipt.Operation == "acquire" && receipt.Instance != nil && (receipt.Status == "created" || receipt.Status == "ready") {
            args := []string{"cloud", "bind", "--request", context.RequestID}
            if receipt.Replace {
                args = append(args, "--replace")
            }
            action("resume_binding", false, args...)
        } else {
            action("inspect_request", false, "cloud", "requests", context.RequestID)
            if path == "cloud acquire" && receipt != nil && receipt.Status == "uncertain" && receipt.Instance == nil && receipt.Settings.Provider == "autodl" {
                action("list_instances", false, "cloud", "list", "--account", receipt.Account, "--product", receipt.Plan.Product, "--limit", "1000")
            }
        }
    } else if path != "cloud info" && context.InstanceID != "" && context.Stage != "released" && (f == nil || f.Code != "INSTANCE_RELEASED" && f.Code != "INSTANCE_NOT_FOUND") {
        args := []string{"cloud", "info", context.InstanceID, "--account", context.Account, "--product", context.Product}
        action("observe_instance", false, args...)
    }
    if path == "cloud start" && f != nil && f.Code == "NO_STOCK" && !c.grammar.Cloud.Start.NoGPU {
        id := c.grammar.Cloud.Start.ID
        if id != "" {
            noGPUArgs := []string{"cloud", "start", id, "--no-gpu"}
            if context.Account != "" {
                noGPUArgs = append(noGPUArgs, "--account", context.Account)
            }
            if context.Product != "" {
                noGPUArgs = append(noGPUArgs, "--product", context.Product)
            }
            action("start_no_gpu", true, withDeadline(noGPUArgs)...)
            if t, ok := c.app.Resources.Settings.Targets[id]; ok && t.Cloud != nil {
                action("clone_replace", true, withDeadline([]string{"cloud", "acquire", id, "--clone-from", id, "--replace"})...)
            }
        }
    }
    if f != nil && f.Code == "CLOUD_TOO_MANY_INSTANCES" && context.Account != "" {
        args := []string{"cloud", "list", "--account", context.Account}
        if context.Product != "" {
            args = append(args, "--product", context.Product)
        }
        action("list_instances", false, args...)
    }
    if f != nil && f.Input != nil && f.Input.Argument == "--image" {
        args := []string{"cloud", "catalog", "image"}
        if context.Account != "" {
            args = append(args, "--account", context.Account)
        }
        if context.Product != "" {
            args = append(args, "--product", context.Product)
        }
        action("choose_image", false, args...)
    }
    return constructionErr
}

type cloudProfilesResult struct {
    Profiles []client.CloudProfile `json:"profiles"`
}
