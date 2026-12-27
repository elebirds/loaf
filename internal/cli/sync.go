package cli

import (
    "context"
    "fmt"
    "io"
    "strconv"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
)

func (c *invocation) push(ctx context.Context) (any, error) {
    v := c.grammar.Push
    if v.LocalPath == nil {
        return complete(c.app.Projects.Sync(ctx, client.SyncInput{
            Target: c.grammar.Target, DryRun: v.DryRun, Checksum: v.Checksum,
            AllowLarge: v.AllowLarge, Policy: c.policy,
        }, c.progress))
    }
    if v.SharedDir == nil {
        return nil, fault.Invalid("shared-dir", "missing_argument", "push_pair")
    }
    in := client.UploadInput{
        LocalPath: *v.LocalPath, SharedDir: *v.SharedDir, Target: c.grammar.Target,
        DryRun: v.DryRun, Checksum: v.Checksum, AllowLarge: deref(v.AllowLarge), Policy: c.policy,
    }
    if in.DryRun {
        return complete(c.app.Projects.Upload(ctx, in, nil))
    }
    result, err := c.app.Projects.Upload(ctx, in, c.progress)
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

func printSync(out io.Writer, r client.SyncResult, l *i18n.Localizer) {
    if r.DryRun {
        fmt.Fprintln(out, l.Text("sync_preview"))
    } else {
        fmt.Fprintln(out, l.Text("sync_done"))
    }
    fmt.Fprintln(out, l.Text("sync_selection", map[string]any{"Count": r.SelectedFiles, "Bytes": r.SelectedBytes}))
    if r.SelectedBytes >= 1<<30 {
        fmt.Fprintln(out, l.Text("source_large_warning"))
    }
    ignore := "sync_ignore_on"
    if !r.Policy.RespectGitignore {
        ignore = "sync_ignore_off"
    }
    fmt.Fprintln(out, l.Text(ignore))
    if r.ChangedFiles != nil {
        fmt.Fprintln(out, l.Text("sync_changes", map[string]any{"Count": *r.ChangedFiles}))
        fmt.Fprintln(out, l.Text("push_directory", map[string]any{"Path": r.RemoteDir}))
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
