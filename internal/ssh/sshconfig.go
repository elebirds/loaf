package ssh

import (
    "bytes"
    "context"
    "errors"
    "fmt"
    "io"
    "net"
    "net/url"
    "os"
    "path/filepath"
    "sort"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

const managedIncludeLine = "Include ~/.ssh/config.d/loaf"

type sshConfigOption struct {
    key   string
    value string
}

type parsedEndpoint struct {
    host             string
    explicitHostName bool
    user             string
    port             string
    identityFiles    []string
    proxyJump        string
    strictHostKey    string
    extra            []sshConfigOption
}

var canonicalSSHConfigKeys = map[string]string{
    "connecttimeout":       "ConnectTimeout",
    "connectionattempts":   "ConnectionAttempts",
    "serveraliveinterval":  "ServerAliveInterval",
    "serveralivecountmax":  "ServerAliveCountMax",
    "identitiesonly":       "IdentitiesOnly",
    "identityagent":        "IdentityAgent",
    "userknownhostsfile":   "UserKnownHostsFile",
    "globalknownhostsfile": "GlobalKnownHostsFile",
    "addressfamily":        "AddressFamily",
    "loglevel":             "LogLevel",
}

func parseTargetEndpoint(target config.Target) parsedEndpoint {
    var ep parsedEndpoint
    dest := strings.TrimSpace(target.Destination)
    if strings.HasPrefix(dest, "ssh://") {
        if u, err := url.Parse(dest); err == nil {
            ep.host = u.Hostname()
            ep.port = u.Port()
            if u.User != nil {
                ep.user = u.User.Username()
            }
        }
    } else if dest != "" {
        if at := strings.LastIndexByte(dest, '@'); at >= 0 {
            ep.user = dest[:at]
            dest = dest[at+1:]
        }
        if strings.HasPrefix(dest, "[") && strings.HasSuffix(dest, "]") {
            dest = dest[1 : len(dest)-1]
        }
        ep.host = dest
    }

    var explicitHost, explicitUser, explicitPort string
    seenExtra := map[string]bool{}
    for i := 0; i < len(target.Args); i++ {
        arg := target.Args[i]
        if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
            continue
        }
        flag, val := arg[:2], arg[2:]
        switch flag {
        case "-p", "-l", "-i", "-J", "-F", "-o":
            if val == "" {
                if i+1 >= len(target.Args) {
                    continue
                }
                i++
                val = target.Args[i]
            }
        default:
            continue
        }
        switch flag {
        case "-p":
            if explicitPort == "" {
                explicitPort = val
            }
        case "-l":
            if explicitUser == "" {
                explicitUser = val
            }
        case "-i":
            ep.identityFiles = append(ep.identityFiles, val)
        case "-J":
            if ep.proxyJump == "" {
                ep.proxyJump = val
            }
        case "-o":
            key, optVal, ok := splitSSHOption(val)
            if !ok {
                continue
            }
            lower := strings.ToLower(key)
            switch lower {
            case "hostname":
                if explicitHost == "" {
                    explicitHost = optVal
                }
            case "user":
                if explicitUser == "" {
                    explicitUser = optVal
                }
            case "port":
                if explicitPort == "" {
                    explicitPort = optVal
                }
            case "identityfile":
                ep.identityFiles = append(ep.identityFiles, optVal)
            case "proxyjump":
                if ep.proxyJump == "" {
                    ep.proxyJump = optVal
                }
            case "stricthostkeychecking":
                if ep.strictHostKey == "" {
                    ep.strictHostKey = optVal
                }
            default:
                if canonical, ok := canonicalSSHConfigKeys[lower]; ok && !seenExtra[lower] {
                    seenExtra[lower] = true
                    ep.extra = append(ep.extra, sshConfigOption{key: canonical, value: optVal})
                }
            }
        }
    }
    if explicitHost != "" {
        ep.host = explicitHost
        ep.explicitHostName = true
    }
    if explicitUser != "" {
        ep.user = explicitUser
    }
    if explicitPort != "" {
        ep.port = explicitPort
    }
    return ep
}

func splitSSHOption(raw string) (string, string, bool) {
    raw = strings.TrimSpace(raw)
    idx := strings.IndexAny(raw, "= \t")
    if idx <= 0 {
        return "", "", false
    }
    key := raw[:idx]
    val := strings.TrimSpace(strings.TrimLeft(raw[idx:], "= \t"))
    if val == "" {
        return "", "", false
    }
    return key, val, true
}

func quoteSSHConfigValue(v string) string {
    if strings.ContainsAny(v, " \t\"") {
        return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
    }
    return v
}

func quoteProxyBinary(bin string) string {
    replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`", `%`, `%%`)
    return `"` + replacer.Replace(bin) + `"`
}

func cloudHostKeyAlias(provider, id string) string {
    var b strings.Builder
    b.WriteString("loaf-")
    for _, part := range []string{provider, id} {
        if b.Len() > 5 {
            b.WriteByte('-')
        }
        for i := 0; i < len(part); i++ {
            c := part[i]
            if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
                b.WriteByte(c)
            } else {
                b.WriteByte('_')
            }
        }
    }
    if b.Len() <= 6 {
        return ""
    }
    return b.String()
}

// RenderConfig generates OpenSSH config blocks for all configured Loaf targets.
// Cloud targets route through `loaf __ssh-proxy <alias>` so native ssh, scp,
// VS Code Remote, and Cursor automatically resolve live endpoints.
func RenderConfig(targets map[string]config.Target, loafBin string) string {
    if strings.TrimSpace(loafBin) == "" {
        loafBin = "loaf"
    }
    names := make([]string, 0, len(targets))
    for name := range targets {
        target := targets[name]
        if target.Cloud != nil && target.Cloud.Ref.Provider == "colab" {
            continue
        }
        if config.ValidName(name) {
            names = append(names, name)
        }
    }
    sort.Strings(names)

    var b strings.Builder
    b.WriteString("# Managed by loaf — regenerate with `loaf machine ssh-config --write`\n")
    for _, name := range names {
        target := targets[name]
        ep := parseTargetEndpoint(target)
        b.WriteString("\nHost ")
        b.WriteString(name)
        b.WriteByte('\n')
        if target.Cloud != nil {
            user := ep.user
            if user == "" {
                user = "root"
            }
            fmt.Fprintf(&b, "    User %s\n", quoteSSHConfigValue(user))
            fmt.Fprintf(&b, "    ProxyCommand %s __ssh-proxy %s\n", quoteProxyBinary(loafBin), name)
            if alias := cloudHostKeyAlias(target.Cloud.Ref.Provider, target.Cloud.Ref.ID); alias != "" {
                fmt.Fprintf(&b, "    HostKeyAlias %s\n", alias)
            }
            strict := ep.strictHostKey
            if strict == "" {
                strict = "accept-new"
            }
            fmt.Fprintf(&b, "    StrictHostKeyChecking %s\n", quoteSSHConfigValue(strict))
            hasKeepAlive := false
            for _, opt := range ep.extra {
                if strings.EqualFold(opt.key, "ServerAliveInterval") {
                    hasKeepAlive = true
                    break
                }
            }
            if !hasKeepAlive {
                b.WriteString("    ServerAliveInterval 30\n")
            }
            for _, id := range ep.identityFiles {
                fmt.Fprintf(&b, "    IdentityFile %s\n", quoteSSHConfigValue(id))
            }
            for _, opt := range ep.extra {
                fmt.Fprintf(&b, "    %s %s\n", opt.key, quoteSSHConfigValue(opt.value))
            }
            continue
        }
        if ep.host != "" && (ep.explicitHostName || ep.host != name) {
            fmt.Fprintf(&b, "    HostName %s\n", quoteSSHConfigValue(ep.host))
        }
        if ep.user != "" {
            fmt.Fprintf(&b, "    User %s\n", quoteSSHConfigValue(ep.user))
        }
        if ep.port != "" {
            fmt.Fprintf(&b, "    Port %s\n", ep.port)
        }
        for _, id := range ep.identityFiles {
            fmt.Fprintf(&b, "    IdentityFile %s\n", quoteSSHConfigValue(id))
        }
        if ep.proxyJump != "" {
            fmt.Fprintf(&b, "    ProxyJump %s\n", quoteSSHConfigValue(ep.proxyJump))
        }
        if ep.strictHostKey != "" {
            fmt.Fprintf(&b, "    StrictHostKeyChecking %s\n", quoteSSHConfigValue(ep.strictHostKey))
        }
        for _, opt := range ep.extra {
            fmt.Fprintf(&b, "    %s %s\n", opt.key, quoteSSHConfigValue(opt.value))
        }
    }
    return b.String()
}

// WriteConfig writes ~/.ssh/config.d/loaf (mode 0600) and idempotently prepends
// `Include ~/.ssh/config.d/loaf` at the top level of ~/.ssh/config.
func WriteConfig(home string, content string) (string, bool, error) {
    if strings.TrimSpace(home) == "" {
        return "", false, fault.New("BAD_CONFIG", "ssh_config_home", nil)
    }
    sshDir := filepath.Join(home, ".ssh")
    configDir := filepath.Join(sshDir, "config.d")
    loafPath := filepath.Join(configDir, "loaf")
    mainConfig := filepath.Join(sshDir, "config")

    if err := os.MkdirAll(sshDir, 0700); err != nil {
        return "", false, err
    }
    if err := os.MkdirAll(configDir, 0700); err != nil {
        return "", false, err
    }
    if err := writeSSHConfigAtomic(loafPath, []byte(content), 0600); err != nil {
        return "", false, err
    }

    existing, err := os.ReadFile(mainConfig)
    if err != nil && !errors.Is(err, os.ErrNotExist) {
        return loafPath, false, err
    }
    if hasTopLevelLoafInclude(string(existing), loafPath) {
        return loafPath, false, nil
    }

    mode := os.FileMode(0600)
    if info, statErr := os.Stat(mainConfig); statErr == nil {
        mode = info.Mode().Perm() & 0700
        if mode == 0 {
            mode = 0600
        }
    }
    var updated strings.Builder
    updated.WriteString(managedIncludeLine)
    updated.WriteByte('\n')
    if len(existing) > 0 {
        if existing[0] != '\n' {
            updated.WriteByte('\n')
        }
        updated.Write(existing)
    }
    targetConfig := mainConfig
    if resolved, evalErr := filepath.EvalSymlinks(mainConfig); evalErr == nil {
        targetConfig = resolved
    }
    if err := writeSSHConfigAtomic(targetConfig, []byte(updated.String()), mode); err != nil {
        return loafPath, false, err
    }
    return loafPath, true, nil
}

// RemoveHost removes a single-alias Host block from an existing Loaf export.
// It leaves shared patterns, other entries and ~/.ssh/config untouched.
func RemoveHost(home, name string) error {
    if strings.TrimSpace(home) == "" {
        return fault.New("BAD_CONFIG", "ssh_config_home", nil)
    }
    if !config.ValidName(name) {
        return fault.New("BAD_CONFIG", "invalid_target", nil)
    }
    dest := filepath.Join(home, ".ssh", "config.d", "loaf")
    info, err := os.Lstat(dest)
    if errors.Is(err, os.ErrNotExist) {
        return nil
    }
    if err != nil {
        return err
    }
    if !info.Mode().IsRegular() {
        return nil
    }
    data, err := os.ReadFile(dest)
    if err != nil {
        return err
    }
    var kept strings.Builder
    removing, changed := false, false
    for line := range strings.SplitAfterSeq(string(data), "\n") {
        if key, value, ok := splitSSHOption(line); ok {
            switch {
            case strings.EqualFold(key, "Host"):
                removing = value == name
                changed = changed || removing
            case strings.EqualFold(key, "Match"):
                removing = false
            }
        }
        trimmed := strings.TrimSpace(line)
        if !removing || trimmed == "" || strings.HasPrefix(trimmed, "#") {
            kept.WriteString(line)
        }
    }
    if !changed {
        return nil
    }
    return writeSSHConfigAtomic(dest, []byte(kept.String()), 0600)
}

func writeSSHConfigAtomic(dest string, data []byte, mode os.FileMode) error {
    dir := filepath.Dir(dest)
    f, err := os.CreateTemp(dir, ".loaf-ssh-*")
    if err != nil {
        return err
    }
    tmp := f.Name()
    defer os.Remove(tmp)
    if err := f.Chmod(mode); err != nil {
        f.Close()
        return err
    }
    if _, err := f.Write(data); err != nil {
        f.Close()
        return err
    }
    if err := f.Sync(); err != nil {
        f.Close()
        return err
    }
    if err := f.Close(); err != nil {
        return err
    }
    return os.Rename(tmp, dest)
}

func hasTopLevelLoafInclude(configText, loafPath string) bool {
    slashPath := filepath.ToSlash(loafPath)
    for _, rawLine := range strings.Split(configText, "\n") {
        line := strings.TrimSpace(rawLine)
        if line == "" || strings.HasPrefix(line, "#") {
            continue
        }
        key, rest, ok := splitSSHOption(line)
        if !ok {
            continue
        }
        lower := strings.ToLower(key)
        if lower == "host" || lower == "match" {
            // An Include inside a Host/Match block is conditional, not global.
            return false
        }
        if lower != "include" {
            continue
        }
        for _, token := range splitSSHIncludeTokens(rest) {
            cleaned := filepath.ToSlash(strings.Trim(token, `"`))
            switch cleaned {
            case "~/.ssh/config.d/loaf", "config.d/loaf", "~/.ssh/config.d/*", "config.d/*", slashPath:
                return true
            }
            if token == loafPath {
                return true
            }
        }
    }
    return false
}

func splitSSHIncludeTokens(rest string) []string {
    var tokens []string
    var cur strings.Builder
    inQuote := false
    for i := 0; i < len(rest); i++ {
        ch := rest[i]
        switch {
        case ch == '"':
            inQuote = !inQuote
        case !inQuote && (ch == ' ' || ch == '\t'):
            if cur.Len() > 0 {
                tokens = append(tokens, cur.String())
                cur.Reset()
            }
        default:
            cur.WriteByte(ch)
        }
    }
    if cur.Len() > 0 {
        tokens = append(tokens, cur.String())
    }
    return tokens
}

// Proxy resolves a live cloud endpoint or static host:port, dials TCP, and pipes
// in/out bidirectionally for OpenSSH ProxyCommand.
func (c *Client) Proxy(ctx context.Context, target config.Target, in io.Reader, out io.Writer) error {
    if err := Validate(target); err != nil {
        return err
    }
    if target.Cloud != nil {
        if c.Resolve == nil {
            return fault.New("CLOUD_FAILED", "cloud_failed", nil)
        }
        resolved, _, err := c.Resolve(ctx, target)
        if err != nil {
            return fault.At(err, "cloud_connection")
        }
        if resolved.Cloud != nil {
            return fault.New("BAD_CONFIG", "cloud_config", nil)
        }
        if err := Validate(resolved); err != nil {
            return err
        }
        target = resolved
    }
    ep := parseTargetEndpoint(target)
    if ep.host == "" {
        return fault.New("BAD_CONFIG", "ssh_input", nil)
    }
    port := ep.port
    if port == "" {
        port = "22"
    }
    if in == nil {
        in = bytes.NewReader(nil)
    }
    if out == nil {
        out = io.Discard
    }
    addr := net.JoinHostPort(ep.host, port)
    dialer := net.Dialer{Timeout: 10 * time.Second}
    conn, err := dialer.DialContext(ctx, "tcp", addr)
    if err != nil {
        return fault.Wrap("SSH_FAILED", "ssh_failed", err)
    }
    defer conn.Close()
    stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
    defer stopClose()

    inDone := make(chan error, 1)
    go func() {
        _, copyErr := io.Copy(conn, in)
        if copyErr == nil {
            if tcp, ok := conn.(*net.TCPConn); ok {
                _ = tcp.CloseWrite()
            }
        } else {
            _ = conn.Close()
        }
        inDone <- copyErr
    }()

    _, outErr := io.Copy(out, conn)
    _ = conn.Close()
    if ctx.Err() != nil {
        return ctx.Err()
    }
    if errors.Is(outErr, net.ErrClosed) {
        inErr := <-inDone
        if inErr != nil && !errors.Is(inErr, net.ErrClosed) {
            return fault.Wrap("SSH_FAILED", "ssh_failed", inErr)
        }
        return nil
    }
    if outErr != nil {
        return fault.Wrap("SSH_FAILED", "ssh_failed", outErr)
    }
    select {
    case inErr := <-inDone:
        if inErr != nil && !errors.Is(inErr, net.ErrClosed) {
            return fault.Wrap("SSH_FAILED", "ssh_failed", inErr)
        }
    default:
    }
    return nil
}
