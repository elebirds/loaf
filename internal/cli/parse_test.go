package cli

import (
    "bytes"
    "context"
    "errors"
    "slices"
    "strings"
    "testing"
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
