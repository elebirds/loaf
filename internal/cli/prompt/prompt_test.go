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
