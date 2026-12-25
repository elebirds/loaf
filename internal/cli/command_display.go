package cli

import (
    "fmt"
    "strings"
    "unicode"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/fault"
)

type nextAction struct {
    Kind                 string   `json:"kind"`
    Command              []string `json:"command"`
    RequiresConfirmation bool     `json:"requires_confirmation"`
}

// commandDisplay quotes public argv for a POSIX shell without expansion.
// Unrepresentable/control bytes fail rather than appearing as terminal controls
// or being silently replaced. The returned error never contains the input.
func commandDisplay(argv []string) (string, error) {
    words := make([]string, len(argv))
    for i, arg := range argv {
        if !displayableCommandWord(arg) {
            return "", commandDisplayError()
        }
        // Include history and brace expansion for interactive Bash/zsh.
        if arg == "" || strings.HasPrefix(arg, "=") || strings.ContainsFunc(arg, func(r rune) bool {
            return unicode.IsSpace(r) || strings.ContainsRune("|&;<>()$`\\\"'*?[]#~!{}", r)
        }) {
            arg = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
        }
        words[i] = arg
    }
    return strings.Join(words, " "), nil
}

func displayableCommandWord(word string) bool {
    return utf8.ValidString(word) && !strings.ContainsFunc(word, func(r rune) bool {
        return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
    })
}

// newNextAction copies an already selected domain action into the existing JSON
// contract. Callers supply public inputs, never historical private execution
// specs, secrets or guessed values. Tests validate the generated grammar.
func newNextAction(kind string, argv []string, requiresConfirmation bool) (nextAction, error) {
    if kind == "" || strings.ContainsFunc(kind, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
        return nextAction{}, commandDisplayError()
    }
    if len(argv) < 2 || argv[0] != "loaf" || argv[1] == "" {
        return nextAction{}, commandDisplayError()
    }
    programArgs := false
    for _, word := range argv[1:] {
        if !displayableCommandWord(word) {
            return nextAction{}, commandDisplayError()
        }
        if word == "--" && (argv[1] == "run" || argv[1] == "exec") {
            programArgs = true
        }
        if !programArgs && actionApprovalFlag(word) {
            return nextAction{}, commandDisplayError()
        }
    }
    return nextAction{Kind: kind, Command: append([]string(nil), argv...), RequiresConfirmation: requiresConfirmation}, nil
}

func actionApprovalFlag(word string) bool {
    flag, _, _ := strings.Cut(word, "=")
    return flag == "--yes" || flag == "--show-password" ||
        strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.ContainsRune(flag, 'y')
}

func commandDisplayError() error {
    return fault.Invalid("command", "invalid_value", "invalid_flags")
}

func (p *presenter) printNextActions() error {
    for _, a := range p.nextActions {
        display, err := commandDisplay(a.Command)
        if err != nil {
            return err
        }
        message := "cloud_next_action"
        if p.command == "run" || p.command == "status" {
            message = "run_next_" + a.Kind
        } else if a.Kind == "set_queue_default" {
            message = "queue_next_set_default"
        }
        if _, err := fmt.Fprintln(p.out, p.locale.TextOrFallback(message, display, map[string]any{"Value": display})); err != nil {
            return err
        }
    }
    return nil
}
