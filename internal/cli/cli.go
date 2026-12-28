// Package cli owns argument parsing and localized or structured presentation.
package cli

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "runtime/debug"
    "strconv"
    "strings"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
)

// Options are assembled by the executable, not looked up inside command handlers.
// Interactive reports native terminal capability; --interactive independently
// opts into Loaf forms and never changes SSH's batch/authentication policy.
type Options struct {
    App                        *client.App
    Language                   string
    InitError                  error
    ReadPassword               func(context.Context) ([]byte, error)
    Env                        map[string]string
    In                         io.Reader
    Out, Err                   io.Writer
    TerminalError, Interactive bool
    Trace                      *ssh.Trace
}

type errorView struct {
    Issues            []fault.Issue   `json:"issues,omitempty"`
    Reason            string          `json:"reason,omitempty"`
    Argument          string          `json:"argument,omitempty"`
    HelpCommand       []string        `json:"help_command,omitempty"`
    Location          *fault.Location `json:"location,omitempty"`
    FailureKind       string          `json:"failure_kind,omitempty"`
    FailureReason     string          `json:"failure_reason,omitempty"`
    Code              string          `json:"code"`
    Message           string          `json:"message"`
    Hint              string          `json:"hint,omitempty"`
    Detail            string          `json:"detail,omitempty"`
    AuthStage         string          `json:"auth_stage,omitempty"`
    Stage             string          `json:"stage,omitempty"`
    ExpectedVersion   string          `json:"expected_version,omitempty"`
    ActualVersion     string          `json:"actual_version,omitempty"`
    BlockingRequestID string          `json:"blocking_request_id,omitempty"`
    ExistingRunID     string          `json:"existing_run_id,omitempty"`
    cloud.ProviderDiagnostic
}

type envelope struct {
    Context       *cloudContext    `json:"context,omitempty"`
    NextActions   []nextAction     `json:"next_actions,omitempty"`
    SchemaVersion int              `json:"schema_version"`
    OK            bool             `json:"ok"`
    Data          any              `json:"data,omitempty"`
    Error         *errorView       `json:"error,omitempty"`
    Trace         *ssh.TraceReport `json:"trace,omitempty"`
}

// Execute parses one invocation and returns its public operation exit code.
func Execute(ctx context.Context, args []string, o Options) int {
    if o.Trace == nil {
        o.Trace = &ssh.Trace{}
    }
    o.Trace.Reset()
    model := &grammar{}
    parser, err := newParser(model)
    if err != nil {
        fmt.Fprintln(o.Err, err)
        return 1
    }
    early := bootstrap(parser.Model, args)
    preferred := early.language
    if !early.languageSet {
        preferred = o.Env["LOAF_LANG"]
        if preferred == "" {
            if o.InitError == nil {
                preferred = o.Language
            }
        }
        if preferred == "" {
            preferred = "auto"
        }
    }
    l, langErr := i18n.New(preferred, o.Env)
    offlineHelp := early.help || early.version || early.command == "" || early.command == "cloud" || early.command == "help" || early.command == "version"
    if langErr != nil && !early.languageSet && o.Env["LOAF_LANG"] == "" && offlineHelp {
        l, langErr = i18n.New("auto", o.Env)
    }
    p := &presenter{json: early.json, out: o.Out, err: o.Err, locale: l, trace: o.Trace}
    if early.languageSet && preferred == "" {
        langErr = fault.New("BAD_CONFIG", "language_invalid", map[string]any{"Languages": strings.Join(i18n.Supported(), ", ")})
    }
    if langErr != nil {
        var failure *fault.Error
        if errors.As(langErr, &failure) {
            argument := "--lang"
            if !early.languageSet && o.Env["LOAF_LANG"] != "" {
                argument = "LOAF_LANG"
            }
            failure.Input = &fault.Input{Reason: "invalid_value", Argument: argument, HelpCommand: []string{"loaf", "help"}}
        }
        return p.finish(nil, langErr)
    }
    parsed, err := parse(parser, model, args, early)
    if err != nil {
        return p.finish(nil, err)
    }
    interactive := early.interactive && !early.help && !early.version && early.command != "help" && parsed.path != "version"
    if interactive && early.json {
        return p.finish(nil, inputFailure("conflicting_arguments", "--interactive/--json", "ui_json_conflict", nil, parsed.node))
    }
    ui := interactive && !parsed.help
    if parsed.help {
        help := helpData(parsed.node, l)
        if p.json {
            return p.finish(help, nil)
        }
        if _, err := io.WriteString(o.Out, renderHelp(parsed.node, help, l)); err != nil {
            return 1
        }
        return 0
    }
    p.command = parsed.path
    p.wait = model.Wait
    if p.command == "run" {
        p.wait.Pull = model.Run.Pull
        p.quiet = model.Run.Quiet
    }
    if parsed.path == "version" {
        info, _ := debug.ReadBuildInfo()
        return p.finish(versionData(info), nil)
    }
    if o.InitError != nil {
        return p.finish(nil, o.InitError)
    }
    if model.Target != nil && targetForbidden(parsed.path) {
        return p.finish(nil, inputFailure("conflicting_arguments", "--target", "input_target_forbidden", nil, parsed.node))
    }
    stream := parsed.path == "exec" || parsed.path == "logs" && model.Logs.Follow || parsed.path == "cloud search" && model.Cloud.Search.Watch != nil
    if model.Trace {
        if stream || parsed.path == "ssh" || parsed.path == "forward" {
            return p.finish(nil, fault.New("BAD_CONFIG", "trace_finite_only", nil))
        }
        o.Trace.Enable()
    }
    input := prompt.New(prompt.Options{
        In:           o.In,
        Err:          o.Err,
        Interactive:  o.Interactive && !p.json,
        Rich:         ui && o.TerminalError && o.Env["TERM"] != "dumb" && o.Env["NO_COLOR"] == "",
        ReadPassword: o.ReadPassword,
    })
    call := invocation{ui: ui, app: o.App, options: o, grammar: model, output: p, input: input, policy: client.CallPolicy{Batch: p.json || !o.Interactive}}
    var result any
    result, err = call.dispatch(ctx, parsed.path)
    if p.json && stream {
        return p.finishStream(result, err)
    }
    return p.finish(result, err)
}

type presenter struct {
    regionCatalog  []cloud.CatalogItem
    cloudDeclined  bool
    cloudContext   *cloudContext
    nextActions    []nextAction
    wait           waitCommand
    outsideProject bool
    command        string
    json           bool
    quiet          bool
    out, err       io.Writer
    locale         *i18n.Localizer
    trace          *ssh.Trace
    writeErr       error
}

func (p *presenter) stream(data any) error {
    if p.writeErr == nil {
        p.writeErr = json.NewEncoder(p.out).Encode(envelope{SchemaVersion: 1, OK: true, Data: data})
    }
    return p.writeErr
}

func (p *presenter) error(err error) *errorView {
    if err == nil {
        return nil
    }
    var f *fault.Error
    if !errors.As(err, &f) {
        if errors.Is(err, prompt.ErrCanceled) || errors.Is(err, context.Canceled) {
            f = fault.Wrap("OPERATION_CANCELED", "operation_canceled", err)
        } else {
            f = fault.Wrap("OPERATION_FAILED", "internal_error", err)
        }
    }
    parameters := f.Params
    if f.Message == "input_invalid_type" {
        parameters = map[string]any{}
        for k, v := range f.Params {
            parameters[k] = v
        }
        if kind, ok := parameters["Value"].(string); ok {
            parameters["Value"] = p.locale.TextOrFallback("type_"+kind, kind)
        }
    }
    view := &errorView{FailureKind: ssh.FailureKind(err), FailureReason: ssh.FailureReason(err), Code: f.Code, Message: p.locale.Text(f.Message, parameters), Stage: fault.Stage(err), Issues: f.Issues}
    if f.Input != nil {
        if len(view.Issues) == 0 && strings.HasPrefix(p.command, "cloud ") {
            view.Issues = []fault.Issue{{Argument: f.Input.Argument, Reason: f.Input.Reason}}
        }
        view.Reason, view.Argument = f.Input.Reason, f.Input.Argument
        view.Location, view.HelpCommand = f.Input.Location, f.Input.HelpCommand
        if len(view.HelpCommand) == 0 {
            view.HelpCommand = append([]string{"loaf", "help"}, strings.Fields(p.command)...)
        }
    }
    view.ProviderDiagnostic = cloud.Diagnostic(err)
    // JSON also reports Loaf's fallback code for failures without a provider code.
    if p.json && view.ProviderCode == "" {
        view.ProviderCode, _ = f.Params["ProviderCode"].(string)
    }
    if view.HTTPStatus == 0 {
        view.HTTPStatus, _ = f.Params["HTTPStatus"].(int)
    }
    view.AuthStage, _ = f.Params["AuthStage"].(string)
    view.BlockingRequestID, _ = f.Params["BlockingRequestID"].(string)
    if f.Code == "JOB_KEY_EXISTS" {
        view.ExistingRunID, _ = f.Params["RunID"].(string)
    }
    if f.Code == "VERSION_MISMATCH" {
        view.ExpectedVersion, _ = f.Params["Expected"].(string)
        view.ActualVersion, _ = f.Params["Actual"].(string)
    }
    if f.Hint != "" {
        parameters := f.Params
        if view.AuthStage != "" {
            parameters = map[string]any{}
            for key, value := range f.Params {
                parameters[key] = value
            }
            parameters["Stage"] = p.locale.TextOrFallback("cloud_auth_stage_"+view.AuthStage, view.AuthStage)
            if view.HTTPStatus == 0 {
                parameters["HTTPStatus"] = p.locale.Text("cloud_http_status_unavailable")
            }
        }
        view.Hint = p.locale.Text(f.Hint, parameters)
    }
    view.Detail, _ = f.Params["Detail"].(string)
    // A receipt save can fail inside a cloud operation. Keep its original
    // outcome and exit code while explaining the local failure separately.
    state := f
    if f.Code == "CLOUD_FAILED" || f.Code == "CLOUD_UNCONFIRMED" {
        if cause, ok := errors.AsType[*fault.Error](f.Cause); ok {
            state = cause
        }
    }
    switch state.Code {
    case "STATE_BUSY", "STATE_FULL", "STATE_IO", "STATE_TIMEOUT":
        view.Reason = state.Message
        if view.Stage == "" {
            view.Stage = "local_state"
        }
        if state != f {
            view.Detail = p.locale.Text(state.Message)
        }
    }
    if view.Stage == "local_state" || view.Stage == "save_acquisition" {
        view.FailureKind = "local_state"
    }
    // An unconfirmed mutation still needs its original recovery instructions.
    if schema, ok := errors.AsType[*fault.LocalSchemaMismatch](err); ok && exitCode(view) != 3 {
        view.Reason = "local_schema_mismatch"
        view.ActualVersion = strconv.Itoa(schema.Actual)
        view.ExpectedVersion = strconv.Itoa(schema.Expected)
        view.Message = p.locale.Text("local_schema_mismatch", map[string]any{
            "Path": schema.Path, "Actual": schema.Actual, "Expected": schema.Expected,
        })
        if p.json {
            view.Location = &fault.Location{File: schema.Path}
        }
        view.Hint = p.locale.Text("local_schema_client_hint")
        if schema.Development && schema.Actual > 0 && schema.Actual < schema.Expected {
            view.Hint = p.locale.Text("local_schema_reset_hint")
        }
    }
    return view
}

func exitCode(view *errorView) int {
    code := 0
    if view != nil {
        code = 1
        if view.Code == "BAD_CONFIG" {
            code = 2
        }
        if strings.HasPrefix(view.Code, "QUEUE_") && strings.HasSuffix(view.Code, "_UNCONFIRMED") {
            code = 3
        }
        switch view.Code {
        case "SUBMISSION_UNKNOWN", "STOP_UNCONFIRMED", "EXEC_UNCONFIRMED", "CLEAN_UNCONFIRMED", "CLOUD_UNCONFIRMED", "QUEUE_UNCONFIRMED":
            code = 3
        }
    }
    return code
}

// finishStream emits an explicit final event, or only an error if the producer
// already emitted its end event. A failed consumer is never written to again.
func (p *presenter) finishStream(data any, err error) int {
    if p.writeErr != nil {
        return 1
    }
    if data == nil && err == nil {
        return 0
    }
    if data == nil {
        data = struct {
            Type string `json:"type"`
        }{Type: "error"}
    }
    view := p.error(err)
    if err := json.NewEncoder(p.out).Encode(envelope{SchemaVersion: 1, OK: view == nil, Data: data, Error: view}); err != nil {
        return 1
    }
    return exitCode(view)
}

// finish presents one finite result; native streams have no result to repeat.
func (p *presenter) finish(data any, err error) int {
    run, isRun := data.(execution.View)
    if p.quiet && err == nil && (run.ID == "" || run.Submission != "submitted" && run.Submission != "queued") {
        err = fault.New("SUBMISSION_UNKNOWN", "submission_unknown", nil)
    }
    view := p.error(err)
    var actionErr error
    if view != nil && view.ExistingRunID != "" {
        action, err := newNextAction("status", []string{"loaf", "status", view.ExistingRunID}, false)
        if err == nil {
            p.nextActions = []nextAction{action}
        }
    } else if isRun && p.command == "run" && view != nil && run.Reason == "NOT_SUBMITTED" {
        p.runSyncFailure(run, view)
    } else if isRun && (p.command == "run" || p.command == "status" || p.command == "wait") {
        p.nextActions, actionErr = p.runNextActions(run, view)
    }
    if err == nil && actionErr != nil {
        err, view = actionErr, p.error(actionErr)
    }
    if p.json {
        if err := json.NewEncoder(p.out).Encode(envelope{SchemaVersion: 1, OK: view == nil, Data: data, Error: view, Trace: p.trace.Snapshot(), Context: p.cloudContext, NextActions: p.nextActions}); err != nil {
            return 1
        }
        return exitCode(view)
    }
    if trace := p.trace.Snapshot(); trace != nil {
        printTrace(p.err, *trace, p.locale)
    }
    if p.quiet {
        if view == nil {
            if run.Shutdown != nil {
                fmt.Fprintln(p.err, timerResult(p.locale, *run.Shutdown))
            }
            _, writeErr := fmt.Fprintln(p.out, run.ID)
            if writeErr == nil {
                return 0
            }
            view = p.error(writeErr)
        }
        // Keep the run facts and recovery commands out of shell substitutions.
        p.out = p.err
    }
    if handled, renderErr := p.finishCloud(data, view); handled {
        if p.writeErr != nil {
            return 1
        }
        if renderErr != nil && view == nil {
            view = p.error(renderErr)
        }
        return exitCode(view)
    }
    if data != nil {
        if isRun && p.command == "status" {
            printRunDetail(p.out, run, p.locale, true)
        } else if renderErr := printResult(p.out, data, p.locale, view == nil); renderErr != nil && view == nil {
            view = p.error(renderErr)
        }
    }
    if renderErr := p.printNextActions(); renderErr != nil {
        if view == nil {
            view = p.error(renderErr)
        } else {
            fmt.Fprintln(p.err, p.error(renderErr).Message)
        }
    }
    if view != nil {
        fmt.Fprintln(p.err, view.Message)
        printProviderDiagnostic(p.err, view.ProviderDiagnostic, p.locale)
        if view.Location != nil {
            location := view.Location.File
            if view.Location.Line > 0 {
                location += fmt.Sprintf(":%d:%d", view.Location.Line, view.Location.Column)
            }
            if view.Location.Field != "" {
                location += " (" + view.Location.Field + ")"
            }
            fmt.Fprintln(p.err, p.locale.Text("input_location", map[string]any{"Path": location}))
        }
        if view.Stage != "" {
            fmt.Fprintln(p.err, p.locale.Text("operation_stage", map[string]any{"Stage": p.locale.TextOrFallback("operation_stage_"+view.Stage, view.Stage)}))
        }
        if view.Detail != "" {
            fmt.Fprintln(p.err, view.Detail)
        }
        if view.Hint != "" {
            fmt.Fprintln(p.err, view.Hint)
        } else if len(view.HelpCommand) > 0 {
            fmt.Fprintln(p.err, p.locale.Text("input_help_hint", map[string]any{"Command": strings.Join(view.HelpCommand, " ")}))
        }
    }
    return exitCode(view)
}

type checkResult struct {
    Target        string                `json:"target"`
    Report        ssh.Report            `json:"report"`
    Runner        *execution.RunnerInfo `json:"runner,omitempty"`
    Steps         map[string]string     `json:"steps,omitempty"`
    ElapsedMillis int64                 `json:"elapsed_millis"`
    Error         *errorView            `json:"error,omitempty"`
}

func (p *presenter) check(r client.CheckResult) checkResult {
    return checkResult{r.Target, r.Report, r.Runner, r.Steps, r.ElapsedMillis, p.error(r.Error)}
}
