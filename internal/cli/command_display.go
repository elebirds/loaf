package cli

import (
    "fmt"
    "strings"
    "sync"
    "unicode"
    "unicode/utf8"

    "github.com/alecthomas/kong"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "mvdan.cc/sh/v3/syntax"
)

type nextAction struct {
    Kind                 string   `json:"kind"`
    Command              []string `json:"command"`
    RequiresConfirmation bool     `json:"requires_confirmation"`
}

var (
    cachedParserOnce  sync.Once
    cachedParserMu    sync.Mutex
    cachedParserModel *grammar
    cachedParser      *kong.Kong
    cachedParserErr   error
)

func compiledReadParser() (*kong.Kong, *grammar, error) {
    cachedParserOnce.Do(func() {
        cachedParserModel = &grammar{}
        cachedParser, cachedParserErr = newParser(cachedParserModel)
    })
    return cachedParser, cachedParserModel, cachedParserErr
}

func resetKongNode(node *kong.Node) {
    for _, flag := range node.Flags {
        flag.Set = false
        flag.Active = false
    }
    for _, arg := range node.Positional {
        arg.Set = false
        arg.Active = false
    }
    for _, child := range node.Children {
        resetKongNode(child)
    }
}

// uxJCommandDisplay quotes public argv for a POSIX shell without expansion.
// Unrepresentable/control bytes fail rather than appearing as terminal controls
// or being silently replaced. The returned error never contains the input.
func uxJCommandDisplay(argv []string) (string, error) {
    words := make([]string, len(argv))
    for i, arg := range argv {
        if !utf8.ValidString(arg) || strings.ContainsFunc(arg, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
            return "", uxJCommandError()
        }
        word, err := syntax.Quote(arg, syntax.LangPOSIX)
        if err != nil {
            return "", uxJCommandError()
        }
        // POSIX has no history expansion, but copied commands also commonly
        // enter interactive Bash/zsh. Keep their exclamation marks literal.
        if strings.ContainsRune(arg, '!') {
            word = ssh.Quote(arg)
        }
        words[i] = word
    }
    return strings.Join(words, " "), nil
}

func readCommandWithSetFlags(argv []string) (parsedCommand, []string, error) {
    if len(argv) < 2 || argv[0] != "loaf" {
        return parsedCommand{}, nil, uxJCommandError()
    }
    if _, err := uxJCommandDisplay(argv); err != nil {
        return parsedCommand{}, nil, err
    }
    parser, model, err := compiledReadParser()
    if err != nil {
        return parsedCommand{}, nil, uxJCommandError()
    }
    cachedParserMu.Lock()
    defer cachedParserMu.Unlock()
    *model = grammar{}
    resetKongNode(parser.Model.Node)
    parsed, err := parse(parser, model, argv[1:], bootstrap(parser.Model, argv[1:]))
    if err != nil {
        return parsedCommand{}, nil, uxJCommandError()
    }
    copied := *model
    parsed.grammar = &copied
    var setFlags []string
    for _, group := range parsed.node.AllFlags(false) {
        for _, flag := range group {
            if flag.Set {
                setFlags = append(setFlags, flag.Name)
            }
        }
    }
    if parsed.help || parsed.path == "version" {
        return parsed, setFlags, nil
    }
    if copied.Target != nil && targetForbidden(parsed.path) {
        return parsedCommand{}, nil, uxJCommandError()
    }
    if parsed.path == "inspect" && (copied.Inspect.ID == "") == (copied.Inspect.JobKey == nil) {
        return parsedCommand{}, nil, uxJCommandError()
    }
    var args []string
    switch parsed.path {
    case "run":
        args = copied.Run.Argv
    case "exec":
        args = copied.Exec.Argv
    }
    if _, err := commandArgs(args, parsed.path == "exec"); err != nil {
        return parsedCommand{}, nil, uxJCommandError()
    }
    if copied.JSON && (parsed.path == "ssh" || parsed.path == "forward") {
        return parsedCommand{}, nil, uxJCommandError()
    }
    return parsed, setFlags, nil
}

// uxJReadCommand validates a generated command against the cached compiled
// grammar without re-running reflection on every next_action.
func uxJReadCommand(argv []string) (parsedCommand, error) {
    parsed, _, err := readCommandWithSetFlags(argv)
    return parsed, err
}

// uxJNextAction copies an already selected domain action into the existing JSON
// contract. Callers supply public inputs, never historical private execution
// specs, secrets or guessed values.
func uxJNextAction(kind string, argv []string, requiresConfirmation bool) (nextAction, error) {
    if kind == "" || strings.ContainsFunc(kind, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
        return nextAction{}, uxJCommandError()
    }
    _, setFlags, err := readCommandWithSetFlags(argv)
    if err != nil {
        return nextAction{}, err
    }
    for _, name := range setFlags {
        if name == "yes" || name == "show-password" {
            return nextAction{}, uxJCommandError()
        }
    }
    return nextAction{Kind: kind, Command: append([]string(nil), argv...), RequiresConfirmation: requiresConfirmation}, nil
}

func uxJCommandError() error {
    return fault.Invalid("command", "invalid_value", "invalid_flags")
}

func (p *presenter) printNextActions() error {
    for _, a := range p.nextActions {
        display, err := uxJCommandDisplay(a.Command)
        if err != nil {
            return err
        }
        message := "cloud_next_action"
        if p.command == "run" || p.command == "status" {
            message = "run_next_" + a.Kind
        }
        if _, err := fmt.Fprintln(p.out, p.locale.TextOrFallback(message, display, map[string]any{"Value": display})); err != nil {
            return err
        }
    }
    return nil
}
