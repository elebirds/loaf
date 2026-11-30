// Package prompt provides lightweight inline interactive prompts and native
// stream serialization for the CLI. Prompts are strictly disabled when
// non-interactive or in JSON mode.
package prompt

import (
    "context"
    "errors"
    "fmt"
    "io"
    "os"
    "strconv"
    "strings"

    "charm.land/huh/v2"
    "golang.org/x/term"
)

var (
    ErrNonInteractive   = errors.New("interactive input is disabled")
    ErrInputTooLong     = errors.New("input exceeds its byte limit")
    ErrEmptySecret      = errors.New("secret input is empty")
    ErrTerminalRequired = errors.New("secret input requires a terminal")
    ErrCanceled         = errors.New("prompt canceled")
)

// Choice describes one selectable option.
type Choice struct {
    Label string
    Value string
}

// Options configures a single command's prompt session.
type Options struct {
    In           io.Reader
    Err          io.Writer
    Interactive  bool
    Rich         bool
    ReadPassword func(context.Context) ([]byte, error)
}

// Session serializes interactive prompts and native stdin ownership.
type Session struct {
    opts  Options
    owner chan struct{}
}

type fdHolder interface {
    Fd() uintptr
}

// New creates a command-scoped prompt session.
func New(opts Options) *Session {
    if opts.In == nil {
        opts.In = strings.NewReader("")
    }
    if opts.Err == nil {
        opts.Err = io.Discard
    }
    if opts.Rich {
        inFD, inOK := opts.In.(fdHolder)
        errFD, errOK := opts.Err.(fdHolder)
        opts.Rich = opts.Interactive && inOK && errOK && term.IsTerminal(int(inFD.Fd())) && term.IsTerminal(int(errFD.Fd()))
    }
    return &Session{opts: opts, owner: make(chan struct{}, 1)}
}

// Rich reports whether inline TUI widgets can render on the current terminal.
func (s *Session) Rich() bool { return s.opts.Rich }

func (s *Session) acquire(ctx context.Context, interactive bool) error {
    if err := ctx.Err(); err != nil {
        return err
    }
    if interactive && !s.opts.Interactive {
        return ErrNonInteractive
    }
    select {
    case s.owner <- struct{}{}:
        if err := ctx.Err(); err != nil {
            <-s.owner
            return err
        }
        return nil
    case <-ctx.Done():
        return ctx.Err()
    }
}

func (s *Session) release() { <-s.owner }

// WithNative grants one foreground native operation exclusive stdin ownership.
func (s *Session) WithNative(ctx context.Context, operation func() error) error {
    if err := s.acquire(ctx, false); err != nil {
        return err
    }
    defer s.release()
    return operation()
}

func (s *Session) runHuh(ctx context.Context, fields ...huh.Field) error {
    form := huh.NewForm(huh.NewGroup(fields...)).
        WithInput(s.opts.In).
        WithOutput(s.opts.Err).
        WithAccessible(false)
    err := form.RunWithContext(ctx)
    if errors.Is(err, huh.ErrUserAborted) {
        return ErrCanceled
    }
    if ctx.Err() != nil {
        return ctx.Err()
    }
    return err
}

// Select asks the user to pick one option from choices.
func (s *Session) Select(ctx context.Context, title, description string, choices []Choice, defaultVal string) (string, error) {
    if err := s.acquire(ctx, true); err != nil {
        return "", err
    }
    defer s.release()
    if len(choices) == 0 {
        return "", ErrCanceled
    }
    selected := defaultVal
    if selected == "" {
        selected = choices[0].Value
    }
    if s.opts.Rich {
        opts := make([]huh.Option[string], len(choices))
        for i, ch := range choices {
            opts[i] = huh.NewOption(ch.Label, ch.Value)
        }
        field := huh.NewSelect[string]().
            Title(title).
            Description(description).
            Options(opts...).
            Height(min(len(choices)+2, 12)).
            Value(&selected)
        if err := s.runHuh(ctx, field); err != nil {
            return "", err
        }
        return selected, nil
    }
    return s.plainSelect(ctx, title, description, choices, selected)
}

// MultiSelect asks the user to pick zero or more options from choices.
func (s *Session) MultiSelect(ctx context.Context, title, description string, choices []Choice, defaults []string) ([]string, error) {
    if err := s.acquire(ctx, true); err != nil {
        return nil, err
    }
    defer s.release()
    if len(choices) == 0 {
        return nil, nil
    }
    selected := append([]string(nil), defaults...)
    if s.opts.Rich {
        defaultSet := make(map[string]bool, len(defaults))
        for _, d := range defaults {
            defaultSet[d] = true
        }
        opts := make([]huh.Option[string], len(choices))
        for i, ch := range choices {
            opts[i] = huh.NewOption(ch.Label, ch.Value).Selected(defaultSet[ch.Value])
        }
        field := huh.NewMultiSelect[string]().
            Title(title).
            Description(description).
            Options(opts...).
            Height(min(len(choices)+2, 12)).
            Value(&selected)
        if err := s.runHuh(ctx, field); err != nil {
            return nil, err
        }
        return selected, nil
    }
    return s.plainMultiSelect(ctx, title, description, choices, selected)
}

// Input asks for a single line of text with optional validation.
func (s *Session) Input(ctx context.Context, title, description, placeholder, defaultVal string, validate func(string) error) (string, error) {
    if err := s.acquire(ctx, true); err != nil {
        return "", err
    }
    defer s.release()
    value := defaultVal
    if s.opts.Rich {
        field := huh.NewInput().
            Title(title).
            Description(description).
            Placeholder(placeholder).
            CharLimit(4097).
            Value(&value)
        if validate != nil {
            field.Validate(validate)
        }
        if err := s.runHuh(ctx, field); err != nil {
            return "", err
        }
        if len(value) > 4096 {
            return "", ErrInputTooLong
        }
        return value, nil
    }
    return s.plainInput(ctx, title, description, defaultVal, 4096, validate)
}

// Confirm asks a yes/no confirmation question.
func (s *Session) Confirm(ctx context.Context, title, description string, defaultYes bool, acceptLabel, rejectLabel string) (bool, error) {
    if err := s.acquire(ctx, true); err != nil {
        return false, err
    }
    defer s.release()
    value := defaultYes
    if s.opts.Rich {
        field := huh.NewConfirm().
            Title(title).
            Description(description).
            Value(&value)
        if acceptLabel != "" {
            field.Affirmative(acceptLabel)
        }
        if rejectLabel != "" {
            field.Negative(rejectLabel)
        }
        if err := s.runHuh(ctx, field); err != nil {
            return false, err
        }
        return value, nil
    }
    if description != "" {
        if err := writeText(s.opts.Err, description+"\n"); err != nil {
            return false, err
        }
    }
    if err := writeText(s.opts.Err, title); err != nil {
        return false, err
    }
    raw, err := readLineBytes(ctx, s.opts.In, 64)
    answer := strings.TrimSpace(string(raw))
    clear(raw)
    if errors.Is(err, io.EOF) {
        return false, ErrCanceled
    }
    if err != nil {
        return false, err
    }
    if answer == "" {
        return defaultYes, nil
    }
    switch strings.ToLower(answer) {
    case "y", "yes", "是":
        return true, nil
    default:
        return false, nil
    }
}

// ConfirmTypedYes displays summary and requires an explicit "yes" confirmation
// for paid or high-impact resource operations.
func (s *Session) ConfirmTypedYes(ctx context.Context, title, summary string) (bool, error) {
    if err := s.acquire(ctx, true); err != nil {
        return false, err
    }
    defer s.release()
    if summary != "" {
        if err := writeText(s.opts.Err, summary+"\n"); err != nil {
            return false, err
        }
    }
    var answer string
    var err error
    if s.opts.Rich {
        field := huh.NewInput().Title(title).Placeholder("yes").CharLimit(65).Value(&answer)
        err = s.runHuh(ctx, field)
    } else {
        answer, err = s.plainInput(ctx, title, "", "", 64, nil)
    }
    if errors.Is(err, io.EOF) {
        return false, ErrCanceled
    }
    if err != nil {
        return false, err
    }
    return strings.TrimSpace(answer) == "yes", nil
}

// PlainText reads one plain line without raw-mode rendering (used for login username).
func (s *Session) PlainText(ctx context.Context, title string, maxBytes int) (string, error) {
    if err := s.acquire(ctx, true); err != nil {
        return "", err
    }
    defer s.release()
    return s.plainInput(ctx, title, "", "", byteLimit(maxBytes), nil)
}

// Secret reads a secret without echo. The caller must clear the returned slice.
func (s *Session) Secret(ctx context.Context, title string, maxBytes int) ([]byte, error) {
    if err := s.acquire(ctx, true); err != nil {
        return nil, err
    }
    defer s.release()
    limit := byteLimit(maxBytes)
    file, isFile := s.opts.In.(*os.File)
    if s.opts.ReadPassword == nil && (!isFile || !term.IsTerminal(int(file.Fd()))) {
        return nil, ErrTerminalRequired
    }
    if err := writeText(s.opts.Err, title); err != nil {
        return nil, err
    }
    var value []byte
    var err error
    if s.opts.ReadPassword != nil {
        value, err = s.opts.ReadPassword(ctx)
    } else {
        value, err = ReadTerminalSecret(ctx, file, limit)
    }
    nlErr := writeText(s.opts.Err, "\n")
    if err == nil {
        err = ctx.Err()
    }
    if err == nil {
        err = nlErr
    }
    if err == nil && len(value) > limit {
        err = ErrInputTooLong
    }
    if err == nil && len(value) == 0 {
        err = ErrEmptySecret
    }
    if err != nil {
        clear(value)
        return nil, err
    }
    return value, nil
}

// ReadSecretLine reads one explicit secret line from stdin (allowed in batch/JSON mode).
func (s *Session) ReadSecretLine(ctx context.Context, maxBytes int) ([]byte, error) {
    if err := s.acquire(ctx, false); err != nil {
        return nil, err
    }
    defer s.release()
    value, err := readLineBytes(ctx, s.opts.In, byteLimit(maxBytes))
    if err == nil && len(value) == 0 {
        err = ErrEmptySecret
    }
    if err != nil {
        clear(value)
        return nil, err
    }
    return value, nil
}

// ReadTerminalSecret disables local echo using x/term across Unix and Windows.
func ReadTerminalSecret(ctx context.Context, input *os.File, maxBytes int) ([]byte, error) {
    if err := ctx.Err(); err != nil {
        return nil, err
    }
    if input == nil || !term.IsTerminal(int(input.Fd())) {
        return nil, ErrTerminalRequired
    }
    value, err := term.ReadPassword(int(input.Fd()))
    if err != nil {
        clear(value)
        return nil, err
    }
    if len(value) > byteLimit(maxBytes) {
        clear(value)
        return nil, ErrInputTooLong
    }
    if len(value) == 0 {
        return nil, ErrEmptySecret
    }
    return value, nil
}

func (s *Session) plainInput(ctx context.Context, title, description, defaultVal string, limit int, validate func(string) error) (string, error) {
    for {
        if description != "" {
            if err := writeText(s.opts.Err, description+"\n"); err != nil {
                return "", err
            }
        }
        promptText := title
        if defaultVal != "" {
            promptText += " [" + defaultVal + "]"
        }
        if !strings.HasSuffix(promptText, " ") && !strings.HasSuffix(promptText, ": ") && !strings.HasSuffix(promptText, "\n") {
            promptText += ": "
        }
        if err := writeText(s.opts.Err, promptText); err != nil {
            return "", err
        }
        raw, err := readLineBytes(ctx, s.opts.In, limit)
        text := string(raw)
        clear(raw)
        if err != nil {
            if errors.Is(err, io.EOF) {
                return "", ErrCanceled
            }
            return "", err
        }
        if text == "" && defaultVal != "" {
            text = defaultVal
        }
        if validate != nil {
            if err := validate(text); err != nil {
                if writeErr := writeText(s.opts.Err, err.Error()+"\n"); writeErr != nil {
                    return "", writeErr
                }
                continue
            }
        }
        return text, nil
    }
}

func (s *Session) plainSelect(ctx context.Context, title, description string, choices []Choice, defaultVal string) (string, error) {
    for {
        if description != "" {
            if err := writeText(s.opts.Err, description+"\n"); err != nil {
                return "", err
            }
        }
        if err := writeText(s.opts.Err, title+"\n"); err != nil {
            return "", err
        }
        for i, ch := range choices {
            mark := " "
            if ch.Value == defaultVal {
                mark = "*"
            }
            if _, err := fmt.Fprintf(s.opts.Err, "  %s %d) %s\n", mark, i+1, ch.Label); err != nil {
                return "", err
            }
        }
        if err := writeText(s.opts.Err, "> "); err != nil {
            return "", err
        }
        raw, err := readLineBytes(ctx, s.opts.In, 256)
        answer := strings.TrimSpace(string(raw))
        clear(raw)
        if err != nil {
            if errors.Is(err, io.EOF) {
                return "", ErrCanceled
            }
            return "", err
        }
        if answer == "" {
            return defaultVal, nil
        }
        if idx, parseErr := strconv.Atoi(answer); parseErr == nil && idx >= 1 && idx <= len(choices) {
            return choices[idx-1].Value, nil
        }
        for _, ch := range choices {
            if answer == ch.Value || answer == ch.Label {
                return ch.Value, nil
            }
        }
    }
}

func (s *Session) plainMultiSelect(ctx context.Context, title, description string, choices []Choice, defaults []string) ([]string, error) {
    defaultSet := make(map[string]bool, len(defaults))
    for _, d := range defaults {
        defaultSet[d] = true
    }
    if description != "" {
        if err := writeText(s.opts.Err, description+"\n"); err != nil {
            return nil, err
        }
    }
    if err := writeText(s.opts.Err, title+"\n"); err != nil {
        return nil, err
    }
    for i, ch := range choices {
        mark := " "
        if defaultSet[ch.Value] {
            mark = "x"
        }
        if _, err := fmt.Fprintf(s.opts.Err, "  [%s] %d) %s\n", mark, i+1, ch.Label); err != nil {
            return nil, err
        }
    }
    if err := writeText(s.opts.Err, "> "); err != nil {
        return nil, err
    }
    raw, err := readLineBytes(ctx, s.opts.In, 1024)
    answer := strings.TrimSpace(string(raw))
    clear(raw)
    if err != nil {
        if errors.Is(err, io.EOF) {
            return nil, ErrCanceled
        }
        return nil, err
    }
    if answer == "" {
        return defaults, nil
    }
    if answer == "0" || answer == "-" || strings.EqualFold(answer, "none") {
        return []string{}, nil
    }
    var picked []string
    seen := map[string]bool{}
    for _, part := range strings.Split(answer, ",") {
        token := strings.TrimSpace(part)
        if token == "" {
            continue
        }
        if idx, parseErr := strconv.Atoi(token); parseErr == nil && idx >= 1 && idx <= len(choices) {
            val := choices[idx-1].Value
            if !seen[val] {
                seen[val] = true
                picked = append(picked, val)
            }
            continue
        }
        for _, ch := range choices {
            if (token == ch.Value || token == ch.Label) && !seen[ch.Value] {
                seen[ch.Value] = true
                picked = append(picked, ch.Value)
                break
            }
        }
    }
    return picked, nil
}

func readLineBytes(ctx context.Context, input io.Reader, maxBytes int) (value []byte, err error) {
    buffer := make([]byte, maxBytes+1)
    used := 0
    defer func() {
        if err != nil {
            clear(buffer)
        }
    }()
    var one [1]byte
    defer clear(one[:])
    for {
        if err := ctx.Err(); err != nil {
            return nil, err
        }
        n, readErr := input.Read(one[:])
        if err := ctx.Err(); err != nil {
            return nil, err
        }
        if n > 0 {
            if one[0] == '\n' {
                if used > 0 && buffer[used-1] == '\r' {
                    used--
                    buffer[used] = 0
                }
                return buffer[:used], nil
            }
            if used == len(buffer) || (used == maxBytes && one[0] != '\r') {
                return nil, ErrInputTooLong
            }
            buffer[used] = one[0]
            used++
        }
        if readErr != nil {
            if errors.Is(readErr, io.EOF) && used > 0 {
                if buffer[used-1] == '\r' {
                    used--
                    buffer[used] = 0
                }
                if used > maxBytes {
                    return nil, ErrInputTooLong
                }
                return buffer[:used], nil
            }
            return nil, readErr
        }
    }
}

func writeText(w io.Writer, text string) error {
    n, err := io.WriteString(w, text)
    if err == nil && n != len(text) {
        return io.ErrShortWrite
    }
    return err
}

func byteLimit(limit int) int {
    if limit <= 0 {
        return 4096
    }
    return limit
}
