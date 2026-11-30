package cli

import (
    "context"
    "fmt"
    "io"
    "path"
    "strconv"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/i18n"
)

func (c *invocation) upload(ctx context.Context) (any, error) {
    v := c.grammar.Upload
    in := client.UploadInput{
        LocalPath: v.LocalPath, SharedDir: v.SharedDir, Target: c.grammar.Target,
        DryRun: v.DryRun, Checksum: v.Checksum, AllowLarge: v.AllowLarge, Policy: c.policy,
    }
    if in.DryRun {
        return complete(c.app.Projects.Upload(ctx, in, nil))
    }
    var result client.UploadResult
    err := c.input.WithNative(ctx, func() error {
        var err error
        result, err = c.app.Projects.Upload(ctx, in, c.progress)
        return err
    })
    if result.LocalPath == "" {
        return nil, err
    }
    return result, err
}

func printUpload(out io.Writer, r client.UploadResult, l *i18n.Localizer, ok bool) {
    if !ok {
        return
    }
    if r.DryRun {
        fmt.Fprintln(out, l.Text("upload_preview", map[string]any{"Path": strconv.Quote(r.LocalPath), "Destination": strconv.Quote(r.SharedDir)}))
    } else {
        fmt.Fprintln(out, l.Text("upload_done", map[string]any{"Target": r.Target, "Path": strconv.Quote(r.RemoteDir)}))
    }
    fmt.Fprintln(out, l.Text("sync_selection", map[string]any{"Count": r.SelectedFiles, "Bytes": r.SelectedBytes}))
    if r.ChangedFiles != nil {
        fmt.Fprintln(out, l.Text("sync_changes", map[string]any{"Count": *r.ChangedFiles}))
    }
}

func printSync(out io.Writer, r syncResult, l *i18n.Localizer) {
    if r.DryRun {
        fmt.Fprintln(out, l.Text("sync_preview"))
    } else {
        fmt.Fprintln(out, l.Text("sync_done"))
    }
    fmt.Fprintln(out, l.Text("sync_selection", map[string]any{"Count": r.SelectedFiles, "Bytes": r.SelectedBytes}))
    if r.SelectedBytes >= 1<<30 {
        fmt.Fprintln(out, l.Text("source_large_warning"))
    }
    fmt.Fprintln(out, l.Text("sync_policy", map[string]any{"Mode": l.Text("sync_mode_" + r.Policy.Mode)}))
    ignore := "sync_ignore_on"
    if !r.Policy.RespectGitignore {
        ignore = "sync_ignore_off"
    }
    fmt.Fprintln(out, l.Text(ignore))
    if r.Policy.Mode == "update" {
        fmt.Fprintln(out, l.Text("sync_update_warning"))
    }
    if r.ChangedFiles != nil {
        fmt.Fprintln(out, l.Text("sync_changes", map[string]any{"Count": *r.ChangedFiles}))
        fmt.Fprintln(out, l.Text("sync_cache", map[string]any{"Path": path.Join(r.RemoteDir, "cache")}))
    }
    if r.DryRun {
        for _, file := range r.Files {
            value := strconv.Quote(file.Path)
            if file.Kind == "symlink" {
                value += " -> " + strconv.Quote(file.Link)
            }
            fmt.Fprintln(out, "  + "+value)
        }
        if len(r.Excluded) > 0 {
            fmt.Fprintln(out, l.Text("sync_exclusions"))
        }
    }
    for _, ex := range r.Excluded {
        if !r.DryRun && ex.Reason != "unsafe_link" && ex.Reason != "broken_link" && ex.Reason != "excluded_link_target" && ex.Reason != "special_file" {
            continue
        }
        reason := l.TextOrFallback("sync_reason_"+ex.Reason, ex.Reason)
        if ex.Rule != "" {
            reason += " (" + strconv.Quote(ex.Rule) + ")"
        }
        fmt.Fprintf(out, "  - %s: %s\n", strconv.Quote(ex.Path), reason)
    }
}
