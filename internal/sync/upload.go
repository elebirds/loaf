package sync

import (
    "context"
    "io/fs"
    "os"
    "path/filepath"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/localpath"
)

// UploadPlan measures an explicitly selected file or directory, not traffic or
// a source snapshot. A directory contributes its contents to the shared mount.
type UploadPlan struct {
    Path      string
    Directory bool
    Files     int
    Bytes     int64
    Checksum  bool
}

// PlanUpload checks the selected tree without opening contents or using SSH.
func PlanUpload(ctx context.Context, name string, policy config.SyncPolicy) (UploadPlan, error) {
    var plan UploadPlan
    if err := localpath.Supported(name); err != nil {
        return plan, fault.Wrap("BAD_CONFIG", "upload_local_path", err)
    }
    if !filepath.IsAbs(name) {
        return plan, fault.Invalid("local-path", "invalid_value", "upload_local_path")
    }
    // Resolve symlinks in the containing directory (e.g. macOS /var), not a
    // selected symlink itself. The latter isn't a file or a directory selection.
    parent, err := filepath.EvalSymlinks(filepath.Dir(name))
    if err != nil {
        return plan, fault.Wrap("BAD_CONFIG", "upload_local_path", err)
    }
    name = filepath.Join(parent, filepath.Base(name))
    info, err := os.Lstat(name)
    if err != nil {
        return plan, fault.Wrap("BAD_CONFIG", "upload_local_path", err)
    }
    if !info.IsDir() && !info.Mode().IsRegular() {
        return plan, fault.Invalid("local-path", "invalid_value", "upload_local_path")
    }
    plan = UploadPlan{Path: name, Directory: info.IsDir(), Checksum: policy.Checksum}
    var files []File
    err = filepath.WalkDir(name, func(current string, entry fs.DirEntry, walkErr error) error {
        if walkErr != nil {
            return fault.Wrap("SOURCE_FAILED", "source_read", walkErr)
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        if entry.IsDir() {
            return nil
        }
        if entry.Type()&os.ModeSymlink != 0 {
            if !portableUploadLink(name, current) {
                return fault.Invalid("local-path", "invalid_value", "upload_unsafe_link")
            }
            plan.Files++
            return nil
        }
        if !entry.Type().IsRegular() {
            return fault.Invalid("local-path", "invalid_value", "upload_local_path")
        }
        info, err := entry.Info()
        if err != nil {
            return fault.Wrap("SOURCE_FAILED", "source_read", err)
        }
        plan.Files++
        plan.Bytes += info.Size()
        if !policy.AllowLarge {
            rel, _ := filepath.Rel(name, current)
            if !plan.Directory {
                rel = filepath.Base(name)
            }
            files = append(files, File{Path: filepath.ToSlash(rel), Kind: "file", Size: info.Size()})
        }
        return nil
    })
    if err == nil && !policy.AllowLarge {
        err = checkSizeLimits(files, plan.Bytes, policy.MaxFileSizeBytes, policy.MaxTotalSizeBytes)
    }
    return plan, err
}

func portableUploadLink(root, name string) bool {
    target, err := os.Readlink(name)
    if err != nil || filepath.IsAbs(target) || filepath.VolumeName(target) != "" ||
        !localpath.Contains(root, filepath.Join(filepath.Dir(name), target)) {
        return false
    }
    resolved, err := filepath.EvalSymlinks(name)
    if err != nil || resolved == root || !localpath.Contains(root, resolved) {
        return false
    }
    info, err := os.Stat(resolved)
    return err == nil && (info.IsDir() || info.Mode().IsRegular())
}
