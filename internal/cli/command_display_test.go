package cli

import (
    "encoding/json"
    "reflect"
    "strings"
    "testing"

    "github.com/alecthomas/kong"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "mvdan.cc/sh/v3/shell"
)

func TestHelpGroupsFollowGrammarAndKeepEveryFlag(t *testing.T) {
    model := &struct {
        JSON bool `help:"flag_json"`
        Demo struct {
            Advanced bool `help:"flag_trace" ux-group:"advanced"`
            Common   bool `help:"flag_dry_run" ux-group:"common"`
            Filter   bool `help:"flag_run_tag" ux-group:"conditions"`
        }   `cmd:"" help:"run_short" example:"loaf demo"`
    }{}
    parser, err := kong.New(model, kong.Name("loaf"), kong.NoDefaultHelp())
    if err != nil {
        t.Fatal(err)
    }
    for _, language := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(language, nil)
        h := helpData(parser.Model.Children[0], l)
        previous := -1
        for _, text := range []string{l.Text("help_examples"), "  loaf demo", l.Text("cloud_help_common"), "--common", l.Text("cloud_help_conditions"), "--filter", l.Text("cloud_help_advanced"), "--advanced", l.Text("cloud_help_global"), "--json"} {
            next := strings.Index(h.Help[previous+1:], text)
            if next < 0 {
                t.Fatalf("%s: missing or unordered %q:\n%s", language, text, h.Help)
            }
            previous += next + 1
        }
        actual, _ := newParser(&grammar{})
        for _, node := range commandNodes(actual.Model.Node) {
            h := helpData(node, l)
            for _, flag := range h.Flags {
                // Descriptions/examples can mention another option; count
                // option rows rather than arbitrary text occurrences.
                count := 0
                for _, line := range strings.Split(h.Help, "\n") {
                    if strings.HasPrefix(line, "  --"+flag.Name+" ") || strings.HasPrefix(line, "  -") && strings.Contains(line, ", --"+flag.Name+" ") {
                        count++
                    }
                }
                if count != 1 {
                    t.Fatalf("%s %s: option %s shown %d times", language, node.Path(), flag.Name, count)
                }
                if flag.Configurable != (flag.ConfigKey != "") {
                    t.Fatalf("inconsistent provenance: %s %+v", node.Path(), flag)
                }
            }
        }
    }
    unknown := []helpValue{{Name: "known", Group: "common"}, {Name: "future", Group: "future"}}
    if !reflect.DeepEqual(orderedHelpFlags(unknown), unknown) {
        t.Fatal("unknown group hid a flag")
    }
}

func TestCommandDisplayRoundTrips(t *testing.T) {
    values := []string{"", "plain", "seed 1", "双引号\"与'单引号", "普通文字", "a\u00a0b", "#comment", "~/outputs", "a,b", "a=b", "$HOME", "$(no-command)", "`no-command`", "a;false", "a|b", "*?[x]", "{a,b}", "back\\slash", "!history", "-1", "--yes", "--json"}
    for _, value := range values {
        argv := []string{"loaf", "run", "--", "printf", "%s", value}
        text, err := commandDisplay(argv)
        if err != nil {
            t.Fatal(err)
        }
        read, err := shell.Fields(text, testCommandEnvironment)
        if err != nil || !reflect.DeepEqual(read, argv) {
            t.Fatalf("argv changed: %q -> %q -> %q (%v)", argv, text, read, err)
        }
    }
    text, err := commandDisplay([]string{"loaf", "run", "--wait=0s", "--", "printf", "%s", "can't", ""})
    if err != nil || text != "loaf run --wait=0s -- printf %s 'can'\\''t' ''" {
        t.Fatal("unexpected shell spelling", text, err)
    }
    for _, value := range []string{"private\x00value", "private\nvalue", "private\x1b[31m", "private\rvalue", "private\tvalue", "private\u202evalue", string([]byte{0xff})} {
        text, err := commandDisplay([]string{"loaf", value})
        if err == nil || text != "" || strings.Contains(err.Error(), "private") {
            t.Fatal("unsafe/unrepresentable display", text, err)
        }
    }
}

func assertPublicNextAction(t *testing.T, action nextAction) {
    t.Helper()
    display, err := commandDisplay(action.Command)
    if err != nil {
        t.Fatal(action, err)
    }
    argv, err := shell.Fields(display, testCommandEnvironment)
    if err != nil || !reflect.DeepEqual(argv, action.Command) {
        t.Fatal(action, display, argv, err)
    }
    if len(argv) < 2 || argv[0] != "loaf" {
        t.Fatalf("generated action is missing its command: %q", argv)
    }
    parsed := parseTestArgv(t, argv[1:])
    for _, group := range parsed.node.AllFlags(false) {
        for _, flag := range group {
            if flag.Set && (flag.Name == "yes" || flag.Name == "show-password") {
                t.Fatal("approval or password flag in generated action", argv)
            }
        }
    }
}

func TestHelpExamplesUseSafeDisplayAndRetainHelpOnFailure(t *testing.T) {
    node := parseTestArgv(t, []string{"run"}).node
    for _, language := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(language, nil)
        h := helpData(node, l)
        argv := []string{"loaf", "run", "--", "printf", "%s", "#literal", "~/literal", "!literal", ""}
        h.Examples = [][]string{argv, {"loaf", "PRIVATE\x1b[31m"}}
        var out strings.Builder
        renderHelp(&out, node, h, l, helpCommandGroups(node))
        display, err := commandDisplay(argv)
        if err != nil || !strings.Contains(out.String(), "  "+display+"\n") {
            t.Fatal(out.String(), err)
        }
        read, err := shell.Fields(display, testCommandEnvironment)
        if err != nil || !reflect.DeepEqual(read, argv) {
            t.Fatal(read, err)
        }
        diagnostic := (&presenter{locale: l, command: "run"}).error(commandDisplayError()).Message
        if !strings.Contains(out.String(), diagnostic) || strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), "\x1b") || !strings.Contains(out.String(), "--dry-run") {
            t.Fatal("unsafe example hid help or leaked input", out.String())
        }
    }
}

func TestCanonicalArgvPreservesLiteralAndExplicitValues(t *testing.T) {
    roundTrip := func(argv []string) *grammar {
        t.Helper()
        shown, err := commandDisplay(argv)
        if err != nil {
            t.Fatal(err)
        }
        read, err := shell.Fields(shown, testCommandEnvironment)
        if err != nil || !reflect.DeepEqual(argv, read) {
            t.Fatal(shown, read, err)
        }
        return parseTestArgv(t, read[1:]).grammar
    }
    p := roundTrip([]string{"loaf", "cloud", "profile", "save", "empty", "--region=", "--gpu-model=", "--min-cpus=0", "--continuous=false", "--wait=0s"}).Cloud.Profile.Save
    if !p.Region.Present || p.Region.Values == nil || len(p.Region.Values) != 0 || !p.GPUModel.Present || p.Continuous == nil || *p.Continuous || p.MinCPUs == nil || *p.MinCPUs != 0 || p.Wait == nil || *p.Wait != "0s" {
        t.Fatal("empty/false/zero became omitted", p)
    }
    run := roundTrip([]string{"loaf", "run", "--wait=0s", "--max-runtime=0s", "--checksum=false", "--", "python3", "a b.py", "", "--json", "--rate", "-1"}).Run
    args, err := commandArgs(run.Argv, false)
    if err != nil || !reflect.DeepEqual(args, []string{"python3", "a b.py", "", "--json", "--rate", "-1"}) ||
        run.Wait == nil || *run.Wait != "0s" || run.MaxRuntime == nil || *run.MaxRuntime != "0s" || run.Checksum == nil || *run.Checksum {
        t.Fatal(run, args, err)
    }
}

func TestNextActionCopiesPublicArgvWithoutApproval(t *testing.T) {
    argv := []string{"loaf", "clean", "r_frozen", "--dry-run"}
    action, err := newNextAction("preview_cleanup", argv, false)
    if err != nil || action.Kind != "preview_cleanup" || action.RequiresConfirmation {
        t.Fatal(action, err)
    }
    argv[2] = "r_other"
    if action.Command[2] != "r_frozen" {
        t.Fatal("action aliased caller memory")
    }
    raw, _ := json.Marshal(action)
    var shape map[string]any
    if json.Unmarshal(raw, &shape) != nil || len(shape) != 3 || shape["kind"] != "preview_cleanup" || shape["command"] == nil || shape["requires_confirmation"] != false {
        t.Fatal(string(raw))
    }
    assertPublicNextAction(t, action)
    for _, argv := range [][]string{
        {"loaf"}, {"loaf", ""}, {"other", "clean"}, {"loaf", "logs", "private\nvalue"},
        {"loaf", "clean", "r_frozen", "--yes"}, {"loaf", "clean", "r_frozen", "-y"}, {"loaf", "clean", "r_frozen", "--yes=false"},
        {"loaf", "clean", "r_frozen", "--help", "--yes"}, {"loaf", "clean", "r_frozen", "-iy"},
        {"loaf", "cloud", "credentials", "instance", "--show-password"}, {"loaf", "cloud", "credentials", "instance", "--show-password=true"},
    } {
        a, err := newNextAction("status", argv, false)
        if err == nil || len(a.Command) != 0 || strings.Contains(err.Error(), "private") {
            t.Fatal("unsafe action exported", argv, a, err)
        }
    }
    // The literal program option is not Loaf payment/deletion approval.
    literal, err := newNextAction("run_public_input", []string{"loaf", "run", "--", "program", "--yes"}, true)
    if err != nil {
        t.Fatal(err)
    }
    assertPublicNextAction(t, literal)
}

func TestGeneratedNextActionsRoundTrip(t *testing.T) {
    for _, status := range []string{"running", "queued", "succeeded", "failed", "stopped", "lost", "unknown"} {
        actions, err := runNextActions(execution.View{ID: "r_fixture", Status: status}, false)
        if err != nil || len(actions) == 0 {
            t.Fatal(status, actions, err)
        }
        for _, action := range actions {
            assertPublicNextAction(t, action)
        }
    }

    o, provider := uxFixture(t)
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--dry-run", "--json", "--yes",
        "--image=base-1", "--pool=RTX 4090<=2.90,RTX 4090D<=2.00", "--region=", "--continuous=false", "--webhook=")
    var result struct {
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || provider.creates != 0 ||
        len(result.NextActions) != 1 || !result.NextActions[0].RequiresConfirmation {
        t.Fatal(code, out, stderr)
    }
    assertPublicNextAction(t, result.NextActions[0])
}

func testCommandEnvironment(name string) string {
    switch name {
    case "IFS":
        return " \t\n"
    case "PWD":
        return "/fixture"
    default:
        return "EXPANSION_MUST_NOT_APPEAR"
    }
}
