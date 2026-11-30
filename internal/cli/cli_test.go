package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "regexp"
    "slices"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/ssh"
)

func TestConnectionWorkflowJSON(t *testing.T) {
    o := fixture(t)
    var target config.Target
    var directory string
    var batch bool
    o.Checker = checkStub(func(ctx context.Context, actual config.Target, dir string, noninteractive bool) (ssh.Report, error) {
        target, directory, batch = actual, dir, noninteractive
        return readySSHReport(ctx, actual, dir, noninteractive)
    })
    for _, args := range [][]string{{"machine", "add", "demo", "--ssh", "ssh -p 2222 root@example.com", "--json"}, {"machine", "use", "demo", "--json"}, {"check", "--json"}} {
        code, out, stderr := run(t, o, args...)
        if code != 0 || stderr != "" {
            t.Fatalf("%v: %d %s %s", args, code, out, stderr)
        }
        var e envelope
        if err := json.Unmarshal([]byte(out), &e); err != nil || e.SchemaVersion != 1 || !e.OK {
            t.Fatalf("%s %v", out, err)
        }
    }
    if target.Destination != "root@example.com" || !batch || !strings.Contains(directory, "p_") {
        t.Fatalf("check used target=%+v directory=%q batch=%t", target, directory, batch)
    }
    if _, err := os.Stat(filepath.Join(o.CWD, "loaf.toml")); !os.IsNotExist(err) {
        t.Fatal("use modified shared project configuration")
    }
}

func TestLocalizedHelpAndParserErrors(t *testing.T) {
    for _, args := range [][]string{{"--help"}, {"machine", "add", "--help"}, {"check", "--help"}, {"sync", "--help"}, {"help", "machine", "use"}, {"machine", "add"}, {"check", "--bad"}, {"check", "--timeout", "bad"}, {"bogus"}} {
        for _, lang := range []string{"en", "zh-Hans"} {
            o := fixture(t)
            code, out, stderr := run(t, o, append([]string{"--lang", lang}, args...)...)
            if out+stderr == "" {
                t.Fatalf("empty response: %v", args)
            }
            if strings.Contains(strings.Join(args, " "), "help") {
                if code != 0 {
                    t.Fatalf("help failed %v: %s", args, stderr)
                }
            } else if code != 2 {
                t.Fatalf("invalid args %v: %d %s", args, code, stderr)
            }
            if lang == "zh-Hans" && (strings.Contains(out+stderr, "Usage:") || strings.Contains(out+stderr, "unknown flag") || strings.Contains(out+stderr, "unknown command")) {
                t.Fatalf("untranslated parser/help: %s %s", out, stderr)
            }
        }
    }
}

func TestLanguagePrecedenceAndJSONStability(t *testing.T) {
    o := fixture(t)
    o.Env["LOAF_LANG"] = "zh-Hans"
    _, out, _ := run(t, o, "--help")
    if !strings.Contains(out, "用法") {
        t.Fatal(out)
    }
    _, out, _ = run(t, o, "--lang", "en", "--help")
    if !strings.Contains(out, "Usage") {
        t.Fatal(out)
    }
    var errorsByLanguage []errorView
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "machine", "use", "missing", "--json")
        if code != 2 || stderr != "" {
            t.Fatal(code, out, stderr)
        }
        var e envelope
        if err := json.Unmarshal([]byte(out), &e); err != nil {
            t.Fatal(err)
        }
        errorsByLanguage = append(errorsByLanguage, *e.Error)
    }
    if errorsByLanguage[0].Code != errorsByLanguage[1].Code || errorsByLanguage[0].Message == errorsByLanguage[1].Message {
        t.Fatal(errorsByLanguage)
    }
    for _, args := range [][]string{{"--lang", "zh-Hant", "--json", "version"}, {"--lang=", "--json"}} {
        code, out, _ := run(t, o, args...)
        if code != 2 || !json.Valid([]byte(out)) {
            t.Fatal(code, out)
        }
    }
    code, out, _ := run(t, o, "machine", "add", "demo", "--json")
    if code != 2 || !strings.Contains(out, "BAD_CONFIG") {
        t.Fatal(code, out)
    }
}

func TestGlobalLanguageAndFlagAlignment(t *testing.T) {
    o := fixture(t)
    if err := os.MkdirAll(filepath.Dir(o.Config.ConfigFile), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(o.Config.ConfigFile, []byte("format_version = 1\nlanguage = 'zh-Hans'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    _, out, _ := run(t, o, "--help")
    if !strings.Contains(out, "用法") {
        t.Fatal(out)
    }
    o.Env["LOAF_LANG"] = "en"
    _, out, _ = run(t, o, "--help")
    if !strings.Contains(out, "Usage") {
        t.Fatal(out)
    }
    if padFlag("--lang <值>", 22) != "--lang <值>"+strings.Repeat(" ", 11) {
        t.Fatalf("CJK flag width: %q", padFlag("--lang <值>", 22))
    }
}

func TestPromptCancellationIsNotAFileFailure(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        locale, err := i18n.New(language, nil)
        if err != nil {
            t.Fatal(err)
        }
        output := presenter{locale: locale}
        for _, cause := range []error{prompt.ErrCanceled, context.Canceled} {
            view := output.error(cause)
            if view.Code != "OPERATION_CANCELED" || view.Message != locale.Text("operation_canceled") {
                t.Fatalf("%s: %+v", language, view)
            }
        }
    }
}

func TestHelpVersionAndQueriesStayFinite(t *testing.T) {
    t.Run("offline", func(t *testing.T) {
        o, _ := uxFixture(t)
        o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
            t.Fatal("offline help opened a cloud provider")
            return nil, nil
        }
        opts := o.Options
        opts.App = client.New(o.Dependencies, config.Global{})
        opts.InitError = errors.New("PRIVATE")
        opts.Language = "invalid-personal-language"
        opts.In = noInput{t}
        for _, args := range [][]string{
            nil, {"-i"}, {"--interactive=false"}, {"--json"}, {"-i", "--help"},
            {"cloud"}, {"cloud", "-i"}, {"cloud", "--interactive=false"}, {"cloud", "--json"}, {"help", "cloud", "-i", "--json"},
            {"help", "run", "--json"}, {"version", "-i", "--json"}, {"-i", "--version"},
        } {
            for _, terminal := range []bool{false, true} {
                var out, stderr bytes.Buffer
                opts.Out, opts.Err, opts.Interactive, opts.TerminalError = &out, &stderr, terminal, terminal
                if code := Execute(t.Context(), args, opts); code != 0 || out.Len() == 0 || stderr.Len() != 0 || strings.Contains(out.String(), "PRIVATE") {
                    t.Fatalf("%q, terminal=%t: exit=%d stdout=%s stderr=%s", args, terminal, code, &out, &stderr)
                }
                if slices.Contains(args, "--json") {
                    decodeTestEnvelope(t, out.String())
                }
            }
        }
        for _, args := range [][]string{nil, {"-i"}, {"cloud"}, {"cloud", "-i"}} {
            var out, stderr bytes.Buffer
            opts.Out, opts.Err = &out, &stderr
            args = append([]string{"--lang", "invalid-explicit-language"}, args...)
            if code := Execute(t.Context(), args, opts); code != 2 || out.Len() != 0 || stderr.Len() == 0 {
                t.Fatal(args, code, &out, &stderr)
            }
        }
    })
    t.Run("queries", func(t *testing.T) {
        o, _, _ := psFixture(t)
        o.Queue, o.In = &fakeQueue{}, noInput{t}
        tickingDuration := regexp.MustCompile(`(duration: |耗时：)\S+`)
        for _, args := range [][]string{{"machine"}, {"machine", "list"}, {"status"}, {"queue"}} {
            for _, lang := range []string{"en", "zh-Hans"} {
                for _, terminal := range []bool{false, true} {
                    o.Interactive, o.TerminalError = terminal, terminal
                    base := append([]string{"--lang", lang}, args...)
                    code, out, stderr := run(t, o, base...)
                    gotCode, gotOut, gotStderr := run(t, o, append([]string{"-i"}, base...)...)
                    if code != 0 || out == "" || stderr != "" || gotCode != code ||
                        tickingDuration.ReplaceAllString(gotOut, "${1}<duration>") != tickingDuration.ReplaceAllString(out, "${1}<duration>") ||
                        gotStderr != stderr {
                        t.Fatal(base, terminal, code, out, stderr, gotCode, gotOut, gotStderr)
                    }
                }
            }
        }
    })
}
