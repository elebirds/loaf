package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "reflect"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
)

func TestTargetsAreLocalReadOnlyAndSorted(t *testing.T) {
    o := fixture(t)
    code, out, stderr := run(t, o, "machine", "list", "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"targets":[]`) {
        t.Fatal(code, out, stderr)
    }
    for _, file := range []string{o.Config.ConfigFile, o.State.Path} {
        if _, err := os.Stat(filepath.Dir(file)); !os.IsNotExist(err) {
            t.Fatal("listing created user state", file, err)
        }
    }
    for _, name := range []string{"zeta", "alpha"} {
        if code, out, stderr := run(t, o, "machine", "add", name, "--ssh", "ssh -p 2222 user@invalid.example", "--json"); code != 0 {
            t.Fatal(code, out, stderr)
        }
    }
    code, out, stderr = run(t, o, "machine", "list", "--json")
    var response struct {
        Data client.TargetsResult `json:"data"`
    }
    if err := json.Unmarshal([]byte(out), &response); err != nil || code != 0 || stderr != "" || len(response.Data.Targets) != 2 || response.Data.Targets[0].Name != "alpha" || response.Data.Project.Target != "" {
        t.Fatal(code, out, stderr, err)
    }
    if code, out, stderr := run(t, o, "machine", "show", "zeta", "--json"); code != 0 || !strings.Contains(out, `"name":"zeta"`) || strings.Contains(out, `"name":"alpha"`) {
        t.Fatal(code, out, stderr)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, command := range []string{"list", "show", "remove"} {
            if code, out, stderr := run(t, o, "--lang", lang, "machine", command, "--help"); code != 0 || stderr != "" || out == "" || strings.Contains(out, "<no value>") {
                t.Fatal(code, out, stderr)
            }
        }
        if code, out, stderr := run(t, o, "--lang", lang, "machine", "list"); code != 0 || stderr != "" || !strings.Contains(out, "alpha") || strings.Contains(out, "2222") {
            t.Fatal(code, out, stderr)
        }
    }
    for _, args := range [][]string{{"machine", "show", "missing"}, {"machine", "list", "--target", "zeta"}, {"machine", "remove", "--target", "zeta", "alpha"}} {
        if code, out, stderr := run(t, o, append(args, "--json")...); code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestRemovingSelectedMachinePreservesRunBindingsAndTOML(t *testing.T) {
    o, _ := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    root, _, err := config.Discover(context.Background(), o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    project, err := o.State.Existing(root)
    if err != nil {
        t.Fatal(err)
    }
    before, err := o.State.Runs(project.ID)
    if err != nil || len(before) != 1 {
        t.Fatal(before, err)
    }
    original := "target = 'fallback'\n"
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(original), 0600); err != nil {
        t.Fatal(err)
    }
    if code, out, stderr := run(t, o, "machine", "add", "fallback", "--ssh", "fallback", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "remove", "lab", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"selected":true`) {
        t.Fatal(code, out, stderr)
    }
    after, err := o.State.Runs(project.ID)
    if err != nil || !reflect.DeepEqual(before, after) {
        t.Fatal(after, err)
    }
    if data, err := os.ReadFile(filepath.Join(o.CWD, "loaf.toml")); err != nil || string(data) != original {
        t.Fatal(string(data), err)
    }
    if code, out, stderr := run(t, o, "machine", "list", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"target":"lab"`) || !strings.Contains(out, `"available":false`) || !strings.Contains(out, `"source":"personal"`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "check", "--json"); code != 2 || stderr != "" || !strings.Contains(out, "lab") {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "status", before[0].ID, "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"target":"lab"`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "logs", before[0].ID, "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"target":"lab"`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "use", "fallback", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    selected, err := o.State.Existing(root)
    if err != nil {
        t.Fatal(err)
    }
    if name, _, err := config.Resolve("", selected, config.ProjectFile{}, cfg); err != nil || name != "fallback" {
        t.Fatal(name, err)
    }
}

func TestRemovingSharedChoiceDoesNotCreatePersonalFallback(t *testing.T) {
    o := fixture(t)
    original := "target = 'lab'\n"
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(original), 0600); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"lab", "other"} {
        if code, out, stderr := run(t, o, "machine", "add", name, "--ssh", name, "--json"); code != 0 {
            t.Fatal(code, out, stderr)
        }
    }
    if code, out, stderr := run(t, o, "machine", "list", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"source":"project"`) || !strings.Contains(out, `"selected":true`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "remove", "lab", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"selected":true`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "check", "--json"); code != 2 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "list", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"target":"lab"`) || !strings.Contains(out, `"available":false`) {
        t.Fatal(code, out, stderr)
    }
    if _, err := os.Stat(o.State.Path); !os.IsNotExist(err) {
        t.Fatal("local management created personal project selection", err)
    }
    if data, err := os.ReadFile(filepath.Join(o.CWD, "loaf.toml")); err != nil || string(data) != original {
        t.Fatal(string(data), err)
    }
}

func TestMachineSSHConfigRendersStaticAndCloudTargets(t *testing.T) {
    o, _ := uxFixture(t)
    if code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "ssh -p 2222 alice@lab.example", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    binding := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "inst-1"}, Settings: cfg.Cloud.Accounts["main"]}
    if err := o.Config.Add(context.Background(), "gpu", config.Target{RemoteBase: "/root/autodl-tmp/loaf/projects", Cloud: &binding}, false); err != nil {
        t.Fatal(err)
    }
    code, out, stderr := run(t, o, "machine", "ssh-config")
    if code != 0 || stderr != "" || !strings.Contains(out, "Host lab") || !strings.Contains(out, "Host gpu") || !strings.Contains(out, "__ssh-proxy gpu") {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "machine", "ssh-config", "--json")
    var env struct {
        OK   bool                   `json:"ok"`
        Data client.SSHConfigResult `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || !env.OK || env.Data.Targets != 2 || env.Data.Written || !strings.Contains(env.Data.Content, "__ssh-proxy gpu") {
        t.Fatal(code, out, stderr, env)
    }
}

func TestInteractiveMissingMachineNamesDoNotOpenManagementMenus(t *testing.T) {
    o := fixture(t)
    o.In, o.Interactive = noInput{t}, true
    for _, command := range []string{"use", "show", "remove"} {
        code, out, diagnostic := run(t, o, "-i", "machine", command)
        if code != 2 || out != "" || diagnostic == "" {
            t.Fatal(command, code, out, diagnostic)
        }
        code, out, diagnostic = run(t, o, "help", "machine", command, "--json")
        var help struct{ Data helpResult }
        if code != 0 || diagnostic != "" || json.Unmarshal([]byte(out), &help) != nil || len(help.Data.Arguments) != 1 || !help.Data.Arguments[0].Required {
            t.Fatal("machine name is not declared required", command, code, out, diagnostic)
        }
    }
    for _, path := range []string{o.Config.ConfigFile, o.State.Path} {
        if _, err := os.Stat(path); !os.IsNotExist(err) {
            t.Fatal("missing command input wrote state", path, err)
        }
    }
}

func TestMachineAddInteractiveInputsShareTheDirectWorkflow(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        o := fixture(t)
        o.Interactive = true
        o.In = strings.NewReader("lab\nssh -p 2222 user@host\n")
        code, out, diagnostic := run(t, o, "--lang", language, "-i", "machine", "add")
        if code != 0 || !strings.Contains(out, "lab") || strings.Contains(diagnostic, "[y/N]") {
            t.Fatal(code, out, diagnostic)
        }
        settings, err := o.Config.Load()
        if err != nil || settings.Targets["lab"].Destination != "user@host" {
            t.Fatal(settings, err)
        }
        direct := fixture(t)
        if code, out, diagnostic := run(t, direct, "machine", "add", "lab", "--ssh", "ssh -p 2222 user@host", "--json"); code != 0 {
            t.Fatal(code, out, diagnostic)
        }
        expected, err := direct.Config.Load()
        if err != nil || !reflect.DeepEqual(settings.Targets["lab"], expected.Targets["lab"]) {
            t.Fatal("interactive completion changed the saved connection", settings, expected, err)
        }
        before := settings.Targets["lab"]
        o.In = strings.NewReader("lab\nother-host\n")
        code, _, _ = run(t, o, "-i", "machine", "add")
        after, err := o.Config.Load()
        if code != 2 || err != nil || !reflect.DeepEqual(after.Targets["lab"], before) {
            t.Fatal("input completion implicitly replaced an alias", code, after, err)
        }
        o.In = noInput{t}
        code, _, diagnostic = run(t, o, "-i", "machine", "add", "lab", "--ssh", "replacement", "--replace")
        after, err = o.Config.Load()
        if code != 0 || err != nil || after.Targets["lab"].Destination != "replacement" {
            t.Fatal(code, after, diagnostic, err)
        }
    }
}
