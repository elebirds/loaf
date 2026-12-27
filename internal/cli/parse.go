package cli

import (
    "errors"
    "io"
    "strings"

    "github.com/alecthomas/kong"
)

type parsedCommand struct {
    grammar *grammar
    node    *kong.Node
    path    string
    help    bool
}

type bootstrapOptions struct {
    command     string
    json        bool
    interactive bool
    language    string
    languageSet bool
    help        bool
    version     bool
}

func newParser(g *grammar) (*kong.Kong, error) {
    return kong.New(g, kong.Name("loaf"), kong.NoDefaultHelp(), kong.WithHyphenPrefixedParameters(true), kong.Writers(io.Discard, io.Discard))
}

// bootstrap reads only output/locale options using the compiled schema's arity.
// It never executes hooks or validates application configuration.
func bootstrap(model *kong.Application, args []string) bootstrapOptions {
    result := bootstrapOptions{}
    node := model.Node
scan:
    for i := 0; i < len(args); i++ {
        token := args[i]
        if token == "--" {
            break
        }
        if token == "-" || !strings.HasPrefix(token, "-") {
            for _, child := range node.Children {
                if child.Name == token {
                    node = child
                    continue scan
                }
            }
            for _, arg := range node.Positional {
                if arg.PassthroughMode != kong.PassThroughModeNone {
                    // Kong passes the entire argv through from this positional on.
                    break scan
                }
            }
            continue
        }
        key, inline, hasInline := strings.Cut(token, "=")
        if len(key) > 2 && key[1] != '-' {
            shorts := key[1:]
            for j, short := range shorts {
                letter := string(short)
                flag := findFlag(node, "-"+letter)
                if flag == nil {
                    break
                }
                if !flag.IsBool() {
                    // Its value is the rest of this token, or the next token.
                    if j+len(letter) == len(shorts) && !hasInline && i+1 < len(args) {
                        i++
                    }
                    break
                }
                result.apply(flag.Name, "true")
            }
            continue
        }
        flag := findFlag(node, key)
        if flag == nil {
            continue
        }
        raw := "true"
        if hasInline {
            raw = inline
        } else if !flag.IsBool() {
            if i+1 >= len(args) {
                continue
            }
            i++
            raw = args[i]
        }
        result.apply(flag.Name, raw)
    }
    result.command = node.Path()
    return result
}

func (o *bootstrapOptions) apply(name, raw string) {
    if name == "lang" {
        o.language = raw
        o.languageSet = true
        return
    }
    // Match the boolean values accepted by Kong.
    var enabled bool
    switch strings.ToLower(raw) {
    case "true", "1", "yes":
        enabled = true
    case "false", "0", "no":
    default:
        return
    }
    switch name {
    case "json":
        o.json = enabled
    case "interactive":
        o.interactive = enabled
    case "version":
        o.version = enabled
    case "help":
        o.help = enabled
    }
}

func findFlag(node *kong.Node, key string) *kong.Flag {
    for current := node; current != nil; current = current.Parent {
        for _, flag := range current.Flags {
            if key == "--"+flag.Name || (flag.Short != 0 && key == "-"+string(flag.Short)) {
                return flag
            }
        }
    }
    return nil
}

func parse(parser *kong.Kong, g *grammar, args []string, early bootstrapOptions) (parsedCommand, error) {
    traced, err := kong.Trace(parser, args)
    if err != nil {
        return parsedCommand{}, parseFailure()
    }
    node := tracedNode(traced)
    if traced.Error != nil {
        return parsedCommand{}, diagnoseParse(traced)
    }
    if early.version {
        return parsedCommand{g, parser.Model.Node, "version", false}, nil
    }
    if early.help {
        // Kong inserts a default subcommand even for a group's own --help.
        if parent := node.Parent; parent != nil && parent.DefaultCmd == node && early.command == parent.Path() {
            node = parent
        }
        return parsedCommand{g, node, node.Path(), true}, nil
    }
    if node == parser.Model.Node || node.Path() == "cloud" {
        return parsedCommand{g, node, node.Path(), true}, nil
    }
    context, err := parser.Parse(args)
    if err != nil {
        var pe *kong.ParseError
        if errors.As(err, &pe) && pe.Context != nil {
            return parsedCommand{}, diagnoseParse(pe.Context)
        }
        return parsedCommand{}, diagnoseParse(traced)
    }
    node = tracedNode(context)
    if g.VersionFlag {
        return parsedCommand{g, parser.Model.Node, "version", false}, nil
    }
    if g.HelpFlag {
        return parsedCommand{g, node, node.Path(), true}, nil
    }
    path := node.Path()
    if path == "help" {
        node = parser.Model.Node
        for _, name := range g.Help.Command {
            var next *kong.Node
            for _, child := range node.Children {
                if child.Name == name {
                    next = child
                    break
                }
            }
            if next == nil {
                return parsedCommand{}, commandDiagnostic(node, name)
            }
            node = next
        }
        return parsedCommand{g, node, node.Path(), true}, nil
    }
    return parsedCommand{g, node, path, path == "" || path == "cloud"}, nil
}

func tracedNode(ctx *kong.Context) *kong.Node {
    node := ctx.Model.Node
    for _, item := range ctx.Path {
        if item.Command != nil {
            node = item.Command
        }
    }
    return node
}

func parseFailure() error { return inputFailure("invalid_value", "", "invalid_flags", nil, nil) }

func targetForbidden(path string) bool {
    if path == "cloud" || strings.HasPrefix(path, "cloud ") || path == "machine" || strings.HasPrefix(path, "machine ") {
        return true
    }
    switch path {
    case "logs", "stop", "path", "pull", "clean", "wait":
        return true
    }
    return false
}
