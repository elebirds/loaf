package cli

import (
    "bytes"
    "context"
    "errors"
    "os"
    "reflect"
    "slices"
    "strings"
    "testing"

    execution "github.com/elebirds/loaf/internal/run"
)

func TestBundledHelpNeverDispatchesDestructiveCommands(t *testing.T) {
    for _, args := range [][]string{
        {"cloud", "release", "gpu", "-yh"},
        {"clean", "r_123", "-yh"},
        {"clean", "r_123", "-hy"},
    } {
        t.Run(strings.Join(args, " "), func(t *testing.T) {
            g := &grammar{}
            parser, err := newParser(g)
            if err != nil {
                t.Fatal(err)
            }
            early := bootstrap(parser.Model, args)
            parsed, err := parse(parser, g, args, early)
            if err != nil || !early.help || !parsed.help || parsed.path != early.command {
                t.Fatalf("bootstrap=%+v parsed=%+v err=%v", early, parsed, err)
            }

            // Dispatch is unavailable: offline help must still succeed.
            var stdout, stderr bytes.Buffer
            code := Execute(context.Background(), args, Options{
                InitError: errors.New("must not dispatch"),
                Env:       map[string]string{"LANG": "C"},
                Out:       &stdout,
                Err:       &stderr,
            })
            if code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "loaf "+parsed.path) {
                t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
            }
        })
    }
}

func TestBootstrapShortFlagBundlesRespectArity(t *testing.T) {
    for _, tc := range []struct {
        args        []string
        help        bool
        interactive bool
    }{
        {args: []string{"clean", "r_123", "-iy"}, interactive: true},
        {args: []string{"logs", "-fnh"}},
        {args: []string{"logs", "-fn", "10", "-h"}, help: true},
        {args: []string{"clean", "r_123", "-yh", "--help=no"}},
    } {
        g := &grammar{}
        parser, err := newParser(g)
        if err != nil {
            t.Fatal(err)
        }
        got := bootstrap(parser.Model, tc.args)
        if got.help != tc.help || got.interactive != tc.interactive {
            t.Fatalf("%q: bootstrap=%+v, want help=%t interactive=%t", tc.args, got, tc.help, tc.interactive)
        }
    }
}

func TestParseKeepsPassthroughAndHelpVersionCommandsSeparate(t *testing.T) {
    for _, tc := range []struct {
        args []string
        path string
        help bool
        argv []string
    }{
        {args: []string{"exec", "python3", "--version"}, path: "exec", argv: []string{"python3", "--version"}},
        {args: []string{"run", "python3", "--version"}, path: "run", argv: []string{"python3", "--version"}},
        {args: []string{"run", "--", "python3", "--version"}, path: "run", argv: []string{"--", "python3", "--version"}},
        {args: []string{"run", "python3", "--help", "-ih", "--json", "--lang=zh-Hans"}, path: "run", argv: []string{"python3", "--help", "-ih", "--json", "--lang=zh-Hans"}},
        {args: []string{"exec", "-", "--version"}, path: "exec", argv: []string{"-", "--version"}},
        {args: []string{"--version"}, path: "version"},
        {args: []string{"run", "--help"}, path: "run", help: true},
        {args: []string{"machine", "--help"}, path: "machine", help: true},
        {args: []string{"queue", "--help"}, path: "queue", help: true},
        {args: []string{"queue", "list", "--help"}, path: "queue list", help: true},
        {args: []string{"queue"}, path: "queue list"},
        {args: []string{"help", "run"}, path: "run", help: true},
    } {
        t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
            g := &grammar{}
            parser, err := newParser(g)
            if err != nil {
                t.Fatal(err)
            }
            early := bootstrap(parser.Model, tc.args)
            parsed, err := parse(parser, g, tc.args, early)
            if err != nil || parsed.path != tc.path || parsed.help != tc.help {
                t.Fatalf("parsed=%+v err=%v", parsed, err)
            }
            if tc.argv != nil {
                argv := g.Run.Argv
                if tc.path == "exec" {
                    argv = g.Exec.Argv
                }
                if !slices.Equal(argv, tc.argv) || early.help || early.version || early.interactive || early.json || early.languageSet {
                    t.Fatalf("argv=%q bootstrap=%+v, want literal %q", argv, early, tc.argv)
                }
                if tc.argv[0] == "--" {
                    if cmd, err := commandArgs(argv, tc.path == "exec"); err != nil || !slices.Equal(cmd, tc.argv[1:]) {
                        t.Fatalf("command argv=%q err=%v", cmd, err)
                    }
                }
            }
        })
    }
}

func TestRunEnvironmentFlagsEndAtWorkloadDelimiter(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    g := &grammar{}
    parser, err := newParser(g)
    if err != nil {
        t.Fatal(err)
    }
    workload := []string{"--", "python", "-e", "literal=a", "--env=literal=b", "--json", "--lang=zh-Hans"}
    args := append([]string{"run", "-e", "A=x,y", "--env=B=value=tail", "--env", "C="}, workload...)
    early := bootstrap(parser.Model, args)
    command, err := parse(parser, g, args, early)
    if err != nil || command.path != "run" || g.JSON || early.json || early.languageSet ||
        !slices.Equal(g.Run.Env, []string{"A=x,y", "B=value=tail", "C="}) || !slices.Equal(g.Run.Argv, workload) {
        t.Fatal(command, err, early, g.Run.Env, g.Run.Argv)
    }
}

func TestVersionAfterProgramWithoutDelimiterIsAnArgumentError(t *testing.T) {
    for _, command := range []string{"exec", "run"} {
        var stdout, stderr bytes.Buffer
        code := Execute(context.Background(), []string{command, "python3", "--version"}, Options{
            Env: map[string]string{"LANG": "C"},
            Out: &stdout,
            Err: &stderr,
        })
        if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "loaf help "+command) {
            t.Errorf("%s: exit=%d stdout=%q stderr=%q", command, code, stdout.String(), stderr.String())
        }
    }
}

func TestParsedHelpAndVersionFlagsAreCheckedAfterBootstrap(t *testing.T) {
    for _, tc := range []struct {
        args []string
        path string
        help bool
    }{
        {args: []string{"clean", "r_123", "-yh"}, path: "clean", help: true},
        {args: []string{"run", "--version"}, path: "version"},
    } {
        g := &grammar{}
        parser, err := newParser(g)
        if err != nil {
            t.Fatal(err)
        }
        parsed, err := parse(parser, g, tc.args, bootstrapOptions{})
        if err != nil || parsed.path != tc.path || parsed.help != tc.help {
            t.Fatalf("%q: parsed=%+v err=%v", tc.args, parsed, err)
        }
    }
}

func TestInputFailureCopiesParameters(t *testing.T) {
    parsed := parseTestArgv(t, []string{"cloud", "acquire"})
    params := map[string]any{"Value": "int"}
    before := map[string]any{"Value": "int"}
    first := inputFailure("invalid_type", "--limit", "input_invalid_type", params, parsed.node)
    second := inputFailure("invalid_type", "--tail", "input_invalid_type", params, parsed.node)
    if !reflect.DeepEqual(params, before) || first.Params["Argument"] != "--limit" || second.Params["Argument"] != "--tail" {
        t.Fatal("diagnostics share mutable caller parameters", params, first, second)
    }
}

func TestLocalArgumentErrorsNeverPromptOrWriteState(t *testing.T) {
    tests := [][]string{
        {"machine", "add", "fixture"}, {"machine", "add"}, {"machine", "use"}, {"machine", "show"}, {"machine", "remove"},
        {"cloud", "acquire"}, {"run"}, {"sync"}, {"exec", "--"}, {"run", "--wait=PRIVATE", "--", "program"},
        {"status", "--limit=0"}, {"logs", "--tail=-1"}, {"pull", "r_one", "--concurrency=2"}, {"clean"}, {"queue", "enable", "--slots=bad"},
    }
    for _, input := range tests {
        for _, language := range []string{"en", "zh-Hans"} {
            for _, structured := range []bool{false, true} {
                t.Run(strings.Join(input, "_")+"/"+language+"/"+map[bool]string{false: "human", true: "json"}[structured], func(t *testing.T) {
                    o := fixture(t)
                    o.Runs = &execution.Service{Index: o.State}
                    o.Syncer = &fakeSyncer{}
                    o.In = noInput{t}
                    o.Interactive = true
                    o.Queue = &fakeQueue{}
                    args := []string{"--lang", language}
                    if structured {
                        args = append(args, "--json")
                    }
                    args = append(args, input...)
                    code, out, stderr := run(t, o, args...)
                    if code != 2 || strings.Contains(out+stderr, "PRIVATE") {
                        t.Fatal(args, code, out, stderr)
                    }
                    if structured {
                        e := decodeTestEnvelope(t, out)
                        if stderr != "" || e.OK || e.Error == nil || e.Error.Code != "BAD_CONFIG" {
                            t.Fatal(out, stderr)
                        }
                        if len(input) > 1 || input[0] == "clean" {
                            if len(e.Error.HelpCommand) == 0 {
                                t.Fatal("invalid arguments lost their help command", out)
                            }
                        }
                    } else if out != "" || stderr == "" {
                        t.Fatal(out, stderr)
                    }
                    for _, path := range []string{o.Config.ConfigFile, o.State.Path} {
                        if _, err := os.Stat(path); !os.IsNotExist(err) {
                            t.Fatal("local input error wrote state", path, err)
                        }
                    }
                })
            }
        }
    }
}

func TestExplicitInteractiveRequiresTerminalAndConflictsWithJSON(t *testing.T) {
    o := fixture(t)
    o.In = noInput{t}
    for _, terminal := range []bool{false, true} {
        o.Interactive = terminal
        code, out, stderr := run(t, o, "-i", "--json")
        result := decodeTestEnvelope(t, out)
        if code != 2 || stderr != "" || result.Error == nil || result.Error.Code != "BAD_CONFIG" ||
            result.Error.Argument != "--interactive/--json" || result.Error.Reason != "conflicting_arguments" {
            t.Fatal(code, out, stderr)
        }
    }
    o.Interactive = false
    if code, out, stderr := run(t, o, "machine", "add", "-i"); code != 2 || out != "" || !strings.Contains(stderr, "--interactive") {
        t.Fatal(code, out, stderr)
    }
}
