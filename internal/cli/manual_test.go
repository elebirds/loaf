package cli

import (
    "bytes"
    "encoding/json"
    "fmt"
    "io/fs"
    "os"
    "path/filepath"
    "regexp"
    "strings"
    "testing"

    "github.com/alecthomas/kong"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

func commandNodes(node *kong.Node) []*kong.Node {
    nodes := []*kong.Node{node}
    for _, child := range node.Children {
        if !child.Hidden {
            nodes = append(nodes, commandNodes(child)...)
        }
    }
    return nodes
}

func TestREADMEInstallVersionAppliesToShell(t *testing.T) {
    beforeCurl := regexp.MustCompile(`LOAF_VERSION=[^|\r\n]*\bcurl\b`)
    for _, name := range []string{"README.md", "README.zh-Hans.md"} {
        data, err := os.ReadFile(filepath.Join("..", "..", name))
        if err != nil {
            t.Fatal(err)
        }
        if beforeCurl.Match(data) {
            t.Errorf("%s: put LOAF_VERSION on the installer shell, not on curl", name)
        }
    }
}

// Exercise the same argv that readers get in the command reference.
func runHelpExample(t *testing.T, o testOptions, command ...string) (int, string, string) {
    t.Helper()
    code, out, stderr := run(t, o, append([]string{"--json", "help"}, command...)...)
    var reply struct{ Data helpResult }
    if code != 0 || json.Unmarshal([]byte(out), &reply) != nil || len(reply.Data.Examples) == 0 || len(reply.Data.Examples[0]) < 2 {
        t.Fatal(command, code, out, stderr)
    }
    return run(t, o, reply.Data.Examples[0][1:]...)
}

// LOAF_UPDATE_MANUAL=1 regenerates just the command reference from the grammar.
// Ordinary tests compare without writing. Workflows and examples remain prose.
func TestCommandReferenceAndExamples(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        parser, err := newParser(&grammar{})
        if err != nil {
            t.Fatal(err)
        }
        l, _ := i18n.New(lang, nil)
        var out strings.Builder
        if lang == "en" {
            out.WriteString("# Commands and minimal calls\n\n[Home](../../README.md) · [Guide](guide.md) · [简体中文](../zh-Hans/commands.md)\n\n")
            out.WriteString("Use `loaf help run --json` for flags, defaults and examples. Replace `run` with the command you need. Substitute your own names and IDs. `-i` enables terminal prompts, grants no approval and conflicts with `--json`. Check authorization before [cloud operations](cloud.md) or deletion. See [configuration](configuration.md) and [JSON results](json.md).\n\n")
            out.WriteString("## Global options\n\n| Option | Type | Purpose |\n| --- | --- | --- |\n")
        } else {
            out.WriteString("# 命令与最简用法\n\n[首页](../../README.zh-Hans.md) · [使用指南](guide.md) · [English](../en/commands.md)\n\n")
            out.WriteString("用 `loaf help run --json` 查看参数、默认值和示例。把 `run` 换成要查的命令，示例中的名称和 ID 换成自己的。`-i` 只启用终端交互，不代表授权，不能与 `--json` 合用。执行[云操作](cloud.md)或删除前先确认授权。另见[配置](configuration.md)与 [JSON 结果](json.md)。\n\n")
            out.WriteString("## 全局选项\n\n| 选项 | 类型 | 用途 |\n| --- | --- | --- |\n")
        }
        for _, flag := range helpData(parser.Model.Node, l).Flags {
            fmt.Fprintf(&out, "| `--%s` | `%s` | %s |\n", flag.Name, flag.Type, strings.ReplaceAll(flag.Description, "|", "\\|"))
        }
        writeSection := func(level, group string) {
            fmt.Fprintf(&out, "\n%s %s\n\n", level, strings.TrimRight(l.Text("group_"+group), ":："))
            if lang == "en" {
                out.WriteString("| Example | Purpose |\n| --- | --- |\n")
            } else {
                out.WriteString("| 调用示例 | 用途 |\n| --- | --- |\n")
            }
        }
        writeCommand := func(node *kong.Node) {
            h := helpData(node, l)
            if len(h.Examples) == 0 {
                t.Fatalf("no minimal example: %s", node.FullPath())
            }
            for _, argv := range h.Examples {
                if _, err := commandDisplay(argv); err != nil {
                    t.Fatalf("unsafe example for %s: %v", node.FullPath(), err)
                }
                g := &grammar{}
                p, err := newParser(g)
                if err != nil {
                    t.Fatal(err)
                }
                if _, err := parse(p, g, argv[1:], bootstrap(p.Model, argv[1:])); err != nil {
                    t.Fatalf("invalid example %v: %v", argv, err)
                }
            }
            display, err := commandDisplay(h.Examples[0])
            if err != nil {
                t.Fatal(err)
            }
            // A group may use a child's invocation as its example.
            for _, child := range node.Children {
                if display == child.FullPath() {
                    return
                }
            }
            fmt.Fprintf(&out, "| `%s` | %s |\n", display, strings.ReplaceAll(l.Text(node.Help), "|", "\\|"))
        }
        for _, group := range helpCommandGroups(parser.Model.Node) {
            writeSection("##", group)
            for _, root := range parser.Model.Children {
                if root.Hidden || root.Tag.Group != group {
                    continue
                }
                subgroups := helpCommandGroups(root)
                if len(subgroups) == 0 {
                    for _, node := range commandNodes(root) {
                        writeCommand(node)
                    }
                    continue
                }
                writeCommand(root)
                for _, subgroup := range subgroups {
                    writeSection("###", subgroup)
                    for _, child := range root.Children {
                        if !child.Hidden && child.Tag.Group == subgroup {
                            for _, node := range commandNodes(child) {
                                writeCommand(node)
                            }
                        }
                    }
                }
            }
        }
        expected := out.String()
        file := filepath.Join("..", "..", "manual", lang, "commands.md")
        if os.Getenv("LOAF_UPDATE_MANUAL") == "1" {
            if err := os.WriteFile(file, []byte(expected), 0644); err != nil {
                t.Fatal(err)
            }
        }
        data, err := os.ReadFile(file)
        if err != nil || string(data) != expected {
            t.Fatalf("command reference differs: %s; regenerate with LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples", file)
        }
    }
}

func TestPublicDocumentationLinks(t *testing.T) {
    root := filepath.Join("..", "..")
    links := regexp.MustCompile(`\[[^\]\n]+\]\(([^)]+)\)`)
    files := []string{"README.md", "README.zh-Hans.md"}
    for _, dir := range []string{"manual", "skills"} {
        err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
            if err != nil {
                return err
            }
            if !d.IsDir() && strings.HasSuffix(path, ".md") {
                rel, _ := filepath.Rel(root, path)
                files = append(files, rel)
            }
            return nil
        })
        if err != nil {
            t.Fatal(err)
        }
    }
    for _, file := range files {
        path := filepath.Join(root, file)
        data, err := os.ReadFile(path)
        if err != nil {
            t.Fatal(err)
        }
        for _, match := range links.FindAllStringSubmatch(string(data), -1) {
            link := strings.SplitN(match[1], "#", 2)[0]
            if strings.HasPrefix(link, "file://") {
                t.Fatalf("machine-local public link in %s: %s", file, link)
            }
            if link == "" || strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
                continue
            }
            if filepath.IsAbs(link) {
                t.Fatalf("nonportable public link in %s: %s", file, link)
            }
            destination := filepath.Join(filepath.Dir(path), filepath.FromSlash(link))
            relative, err := filepath.Rel(root, destination)
            if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || relative == "docs" || strings.HasPrefix(filepath.ToSlash(relative), "docs/") {
                t.Fatalf("public link leaves the packaged sources in %s: %s", file, link)
            }
            if _, err := os.Stat(destination); err != nil {
                t.Errorf("broken link in %s: %s: %v", file, link, err)
            }
        }
    }
}

func TestPublicJSONContractExamples(t *testing.T) {
    files, err := filepath.Glob(filepath.Join("..", "..", "manual", "examples", "*.json"))
    if err != nil || len(files) != 5 {
        t.Fatal(files, err)
    }
    for _, file := range files {
        data, err := os.ReadFile(file)
        if err != nil {
            t.Fatal(err)
        }
        var e struct {
            Schema int             `json:"schema_version"`
            OK     bool            `json:"ok"`
            Data   json.RawMessage `json:"data"`
            Error  *errorView      `json:"error"`
        }
        decoder := json.NewDecoder(bytes.NewReader(data))
        decoder.DisallowUnknownFields()
        if err := decoder.Decode(&e); err != nil || e.Schema != 1 {
            t.Fatal(file, err)
        }
        if strings.Contains(file, "local-history") {
            var h execution.History
            decoder = json.NewDecoder(bytes.NewReader(e.Data))
            decoder.DisallowUnknownFields()
            if err := decoder.Decode(&h); err != nil || h.Source != "local" || h.Total != 2 || len(h.Runs) != 2 || !e.OK || h.Runs[0].ObservedAt.IsZero() || h.Runs[0].Status != "succeeded" {
                t.Fatal(file, err, h)
            }
        } else {
            var v execution.View
            decoder = json.NewDecoder(bytes.NewReader(e.Data))
            decoder.DisallowUnknownFields()
            if err := decoder.Decode(&v); err != nil || v.ID == "" || v.Version == "" || v.Submission != "submitted" {
                t.Fatal(file, err, v)
            }
            if v.WorkDir != wire.RunDir(v.RemoteDir, v.ID)+"/work" {
                t.Fatal("incorrect working directory in", file, v.WorkDir)
            }
            if strings.Contains(file, "training-failed") && (!e.OK || v.Status != "failed" || v.ExitCode == nil || *v.ExitCode != 7) {
                t.Fatal(file, v)
            }
            if strings.Contains(file, "state-error") && (v.Status != "succeeded" || v.StateError == "" || v.QueryError != "" || e.OK) {
                t.Fatal(file, v)
            }
            if strings.Contains(file, "unreachable") && (v.Status != "unknown" || v.ExitCode != nil || e.OK) {
                t.Fatal(file, v)
            }
        }
        if (e.Error == nil) != e.OK {
            t.Fatal("envelope contradicts outcome", file)
        }
    }
}
