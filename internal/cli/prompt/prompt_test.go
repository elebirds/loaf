package prompt

import (
    "bytes"
    "context"
    "errors"
    "reflect"
    "strings"
    "testing"
)

func TestPromptsDisabledWhenNonInteractive(t *testing.T) {
    s := New(Options{In: strings.NewReader("yes\n"), Err: &bytes.Buffer{}, Interactive: false})
    ctx := context.Background()
    if _, err := s.Select(ctx, "Pick", "", []Choice{{Label: "A", Value: "a"}}, "a"); !errors.Is(err, ErrNonInteractive) {
        t.Fatalf("Select: %v", err)
    }
    if _, err := s.MultiSelect(ctx, "Pick", "", []Choice{{Label: "A", Value: "a"}}, nil); !errors.Is(err, ErrNonInteractive) {
        t.Fatalf("MultiSelect: %v", err)
    }
    if _, err := s.Input(ctx, "Name", "", "", "", nil); !errors.Is(err, ErrNonInteractive) {
        t.Fatalf("Input: %v", err)
    }
    if _, err := s.Confirm(ctx, "Sure?", "", false, "Yes", "No"); !errors.Is(err, ErrNonInteractive) {
        t.Fatalf("Confirm: %v", err)
    }
    if _, err := s.ConfirmTypedYes(ctx, "Type yes", "summary"); !errors.Is(err, ErrNonInteractive) {
        t.Fatalf("ConfirmTypedYes: %v", err)
    }
}

func TestPlainInteractivePrimitives(t *testing.T) {
    in := strings.NewReader("2\n1,2\nmy-alias\ny\nyes\n")
    out := &bytes.Buffer{}
    s := New(Options{In: in, Err: out, Interactive: true})
    ctx := context.Background()

    picked, err := s.Select(ctx, "Pick one", "", []Choice{{Label: "First", Value: "one"}, {Label: "Second", Value: "two"}}, "one")
    if err != nil || picked != "two" {
        t.Fatalf("Select: %q %v", picked, err)
    }
    multi, err := s.MultiSelect(ctx, "Pick many", "", []Choice{{Label: "A", Value: "a"}, {Label: "B", Value: "b"}}, nil)
    if err != nil || !reflect.DeepEqual(multi, []string{"a", "b"}) {
        t.Fatalf("MultiSelect: %v %v", multi, err)
    }
    text, err := s.Input(ctx, "Alias", "", "gpu", "gpu", nil)
    if err != nil || text != "my-alias" {
        t.Fatalf("Input: %q %v", text, err)
    }
    ok, err := s.Confirm(ctx, "Proceed? [y/N] ", "", false, "Yes", "No")
    if err != nil || !ok {
        t.Fatalf("Confirm: %v %v", ok, err)
    }
    typed, err := s.ConfirmTypedYes(ctx, "Type yes: ", "Plan summary")
    if err != nil || !typed {
        t.Fatalf("ConfirmTypedYes: %v %v", typed, err)
    }
}

func TestPlainChoicePromptsKeepMatchingAndRetryBehavior(t *testing.T) {
    choices := []Choice{{Label: "Same label", Value: "2"}, {Label: "Same label", Value: "second"}, {Label: "Third", Value: "third"}}
    out := &bytes.Buffer{}
    s := New(Options{In: strings.NewReader("invalid\n 2 \nSame label, Same label, 2,3,invalid\n"), Err: out, Interactive: true})
    got, err := s.Select(t.Context(), "Pick one", "Hint", choices, "2")
    if err != nil || got != "second" {
        t.Fatal(got, err)
    }
    const selectMenu = "Hint\nPick one\n  * 1) Same label\n    2) Same label\n    3) Third\n> "
    if out.String() != selectMenu+selectMenu {
        t.Fatalf("select menu or retry changed: %q", out.String())
    }
    out.Reset()
    multi, err := s.MultiSelect(t.Context(), "Pick many", "Hint", choices, []string{"2"})
    if err != nil || !reflect.DeepEqual(multi, []string{"2", "second", "third"}) {
        t.Fatal(multi, err)
    }
    if out.String() != "Hint\nPick many\n  [x] 1) Same label\n  [ ] 2) Same label\n  [ ] 3) Third\n> " {
        t.Fatalf("multiselect menu changed: %q", out.String())
    }
}

func TestPlainInputRetainsWhitespaceAndRepeatsValidationPrompt(t *testing.T) {
    out := &bytes.Buffer{}
    s := New(Options{In: strings.NewReader(" gpu \n\n"), Err: out, Interactive: true})
    got, err := s.Input(t.Context(), "Alias", "Hint", "", "gpu", func(text string) error {
        if text == "gpu" {
            return nil
        }
        return errors.New("Use gpu")
    })
    if err != nil || got != "gpu" || out.String() != "Hint\nAlias [gpu]: Use gpu\nHint\nAlias [gpu]: " {
        t.Fatal(got, err, out.String())
    }
}

func TestReadSecretLineAndWithNative(t *testing.T) {
    s := New(Options{In: strings.NewReader("secret-token\r\n"), Interactive: false})
    val, err := s.ReadSecretLine(context.Background(), 64)
    if err != nil || string(val) != "secret-token" {
        t.Fatalf("ReadSecretLine: %q %v", val, err)
    }
    ran := false
    if err := s.WithNative(context.Background(), func() error { ran = true; return nil }); err != nil || !ran {
        t.Fatalf("WithNative: ran=%v err=%v", ran, err)
    }
}

func TestPlainPromptsTreatEOFAsCanceled(t *testing.T) {
    ctx := context.Background()
    s := New(Options{In: strings.NewReader(""), Err: &bytes.Buffer{}, Interactive: true})

    // Confirm with defaultYes=true must NOT accept on EOF (Ctrl-D).
    if ok, err := s.Confirm(ctx, "Replace alias? [Y/n] ", "", true, "Yes", "No"); ok || !errors.Is(err, ErrCanceled) {
        t.Fatalf("Confirm(defaultYes=true) on EOF: ok=%v err=%v", ok, err)
    }
    if ok, err := s.Confirm(ctx, "Delete? [y/N] ", "", false, "Yes", "No"); ok || !errors.Is(err, ErrCanceled) {
        t.Fatalf("Confirm(defaultYes=false) on EOF: ok=%v err=%v", ok, err)
    }
    // Input with defaultVal and failing validator must return ErrCanceled immediately without looping.
    calls := 0
    if val, err := s.Input(ctx, "Budget", "", "3.00", "invalid-default", func(string) error {
        calls++
        return errors.New("must be numeric")
    }); val != "" || !errors.Is(err, ErrCanceled) || calls != 0 {
        t.Fatalf("Input on EOF: val=%q err=%v calls=%d", val, err, calls)
    }
    // Input with valid defaultVal must still cancel on EOF rather than accepting default.
    if val, err := s.Input(ctx, "Alias", "", "gpu", "gpu", nil); val != "" || !errors.Is(err, ErrCanceled) {
        t.Fatalf("Input(defaultVal) on EOF: val=%q err=%v", val, err)
    }
    if ok, err := s.ConfirmTypedYes(ctx, "Type yes: ", "summary"); ok || !errors.Is(err, ErrCanceled) {
        t.Fatalf("ConfirmTypedYes on EOF: ok=%v err=%v", ok, err)
    }
    if val, err := s.PlainText(ctx, "Username: ", 64); val != "" || !errors.Is(err, ErrCanceled) {
        t.Fatalf("PlainText on EOF: val=%q err=%v", val, err)
    }
    if val, err := s.Select(ctx, "Pick", "", []Choice{{Label: "A", Value: "a"}}, "a"); val != "" || !errors.Is(err, ErrCanceled) {
        t.Fatalf("Select on EOF: val=%q err=%v", val, err)
    }
    if vals, err := s.MultiSelect(ctx, "Pick", "", []Choice{{Label: "A", Value: "a"}}, []string{"a"}); vals != nil || !errors.Is(err, ErrCanceled) {
        t.Fatalf("MultiSelect on EOF: vals=%v err=%v", vals, err)
    }
}
