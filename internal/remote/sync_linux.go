package remote

import (
    "context"
    "errors"
    "fmt"
    "io"
    "io/fs"
    "os"
    "os/exec"
    "os/signal"
    "path/filepath"
    "slices"
    "strings"
    "syscall"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

type cacheState struct {
    FormatVersion int  `json:"format_version"`
    Complete      bool `json:"complete"`
}

// Receive is the rsync-path wrapper. stdin/stdout belong entirely to rsync;
// only fixed project context is passed in argv, never in the transport stream.
func Receive(in io.Reader, out, diagnostic io.Writer, args []string) int {
    err := receive(in, out, diagnostic, args)
    if err != nil {
        fmt.Fprintf(diagnostic, "LOAF_SYNC_ERROR:%s\n", err.Error())
        return 1
    }
    return 0
}

func receive(in io.Reader, out, diagnostic io.Writer, args []string) error {
    if len(args) < 7 {
        return errors.New("BAD_RECEIVER")
    }
    if !wire.CompatibleVersion(wire.Version, args[0]) {
        return errors.New("VERSION_MISMATCH")
    }
    runID := ""
    native := args[3:]
    if len(native) >= 2 && native[0] == "--run" {
        runID = native[1]
        if !identifier.MatchString(runID) {
            return errors.New("BAD_RECEIVER")
        }
        native = native[2:]
    }
    if len(native) < 4 {
        return errors.New("BAD_RECEIVER")
    }
    argv := append([]string(nil), native...)
    // The wrapper accepts receiving mode at one fixed destination. Other native
    // rsync options are passed transparently, not parsed or version-whitelisted.
    if argv[0] != "--server" || slices.Contains(argv, "--sender") || argv[len(argv)-2] != "." || argv[len(argv)-1] != "cache" {
        return errors.New("BAD_RECEIVER")
    }
    ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
    defer cancel()
    return updateCache(args[1], args[2], func(cache string, lock *os.File) error {
        argv[len(argv)-1] = cache + "/"
        cmd := exec.CommandContext(ctx, "rsync", argv...)
        cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, diagnostic
        cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
        // Retain ownership until the receiver exits, even if this wrapper dies.
        cmd.ExtraFiles = []*os.File{lock}
        cmd.Cancel = func() error {
            err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
            if errors.Is(err, syscall.ESRCH) {
                return os.ErrProcessDone
            }
            return err
        }
        if err := cmd.Run(); err != nil {
            return errors.New("TRANSFER_FAILED")
        }
        if ctx.Err() != nil {
            return errors.New("TRANSFER_FAILED")
        }
        return nil
    }, func(root string) error {
        if runID == "" {
            return nil
        }
        req := wire.Request{FormatVersion: wire.FormatVersion, Version: args[0], Action: "launch", Root: root, ProjectID: args[2], RunID: runID}
        dir, err := runPath(req)
        if err != nil {
            return err
        }
        _, err = copyWork(ctx, req, dir)
        if err != nil {
            return err
        }
        if ctx.Err() != nil {
            return errors.New("TRANSFER_FAILED")
        }
        return nil
    }, func(root string) error {
        if runID == "" {
            return nil
        }
        return preparationAvailability(wire.Request{Root: root, ProjectID: args[2], RunID: runID})
    })
}

func updateCache(root, project string, receive func(string, *os.File) error, afterSync func(string) error, guards ...func(string) error) error {
    root, err := initProject(root, project)
    if err != nil {
        return err
    }
    lock, err := lockProject(root)
    if err != nil {
        return err
    }
    defer lock.Close()
    for _, guard := range guards {
        if err := guard(root); err != nil {
            return err
        }
    }
    if _, err := loadCacheState(root); err != nil {
        return err
    }
    cache := filepath.Join(root, "cache")
    if err := os.Mkdir(cache, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
        return errors.New("WRITE_FAILED")
    }
    info, err := os.Lstat(cache)
    if err != nil || !info.IsDir() {
        return errors.New("UNSAFE_PATH")
    }
    if err := writeCacheState(root, false); err != nil {
        return err
    }
    if err := receive(cache, lock); err != nil {
        return err
    }
    // Commit cache completion before copying work so a copyWork failure
    // never falsely marks a valid synced cache as incomplete.
    if err := writeCacheState(root, true); err != nil {
        return err
    }
    if afterSync != nil {
        return afterSync(root)
    }
    return nil
}

// copyTreeCoW copies a source directory into dst with Linux FICLONE reflink CoW
// fast-path and cancellation support, falling back to regular copy_file_range.
func copyTreeCoW(ctx context.Context, srcRoot, dstRoot string) error {
    if err := os.MkdirAll(dstRoot, 0700); err != nil {
        return err
    }
    return filepath.WalkDir(srcRoot, func(srcPath string, d fs.DirEntry, walkErr error) error {
        if walkErr != nil {
            return walkErr
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        rel, err := filepath.Rel(srcRoot, srcPath)
        if err != nil {
            return err
        }
        if rel == "." {
            return nil
        }
        dstPath := filepath.Join(dstRoot, rel)
        typ := d.Type()
        if typ.IsDir() {
            info, err := d.Info()
            if err != nil {
                return err
            }
            mode := info.Mode().Perm() | 0700
            return os.MkdirAll(dstPath, mode)
        }
        if typ&os.ModeSymlink != 0 {
            target, err := os.Readlink(srcPath)
            if err != nil {
                return err
            }
            return os.Symlink(target, dstPath)
        }
        if !typ.IsRegular() {
            return nil
        }
        info, err := d.Info()
        if err != nil {
            return err
        }
        return copyFileCoW(srcPath, dstPath, info.Mode().Perm())
    })
}

func copyFileCoW(srcPath, dstPath string, mode fs.FileMode) error {
    src, err := os.Open(srcPath)
    if err != nil {
        return err
    }
    defer src.Close()
    dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0600)
    if err != nil {
        return err
    }
    if err := unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())); err == nil {
        return dst.Close()
    }
    if _, err := io.Copy(dst, src); err != nil {
        dst.Close()
        return err
    }
    return dst.Close()
}

// ensureSharedDirs creates persistent project shared/<dir> targets and mounts
// them into runs/<id>/work/<dir> as relative symlinks. Conflicting files,
// non-empty directories, or different symlinks fail instead of being ignored.
func ensureSharedDirs(projectRoot, workDir string, dirs []string) error {
    if len(dirs) == 0 {
        return nil
    }
    sharedRoot := filepath.Join(projectRoot, "shared")
    if err := os.MkdirAll(sharedRoot, 0700); err != nil {
        return errors.New("WRITE_FAILED")
    }
    for _, rel := range dirs {
        if !wire.ValidOutputPath(rel) {
            return errors.New("UNSAFE_PATH")
        }
        target := filepath.Join(sharedRoot, filepath.FromSlash(rel))
        if err := os.MkdirAll(target, 0700); err != nil {
            return errors.New("WRITE_FAILED")
        }
        link := filepath.Join(workDir, filepath.FromSlash(rel))
        if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
            return errors.New("WRITE_FAILED")
        }
        relTarget, err := filepath.Rel(filepath.Dir(link), target)
        if err != nil {
            return errors.New("UNSAFE_PATH")
        }
        if info, err := os.Lstat(link); err == nil {
            if info.Mode()&os.ModeSymlink != 0 {
                if existing, rErr := os.Readlink(link); rErr == nil && existing == relTarget {
                    continue
                }
                return errors.New("UNSAFE_PATH")
            }
            if info.IsDir() {
                entries, rErr := os.ReadDir(link)
                if rErr == nil && len(entries) == 0 {
                    if rmErr := os.Remove(link); rmErr != nil {
                        return errors.New("WRITE_FAILED")
                    }
                } else {
                    return errors.New("UNSAFE_PATH")
                }
            } else {
                return errors.New("UNSAFE_PATH")
            }
        } else if !errors.Is(err, os.ErrNotExist) {
            return errors.New("WRITE_FAILED")
        }
        if err := os.Symlink(relTarget, link); err != nil {
            return errors.New("WRITE_FAILED")
        }
    }
    return nil
}

func resolveSafeRoot(root string) (string, error) {
    if strings.ContainsAny(root, "\x00\r\n") {
        return "", errors.New("UNSAFE_PATH")
    }
    home, err := os.UserHomeDir()
    if err != nil {
        return "", errors.New("UNSAFE_PATH")
    }
    if strings.HasPrefix(root, "~/") {
        root = filepath.Join(home, root[2:])
    }
    if !filepath.IsAbs(root) {
        return "", errors.New("UNSAFE_PATH")
    }
    for _, part := range strings.Split(root, "/") {
        if part == ".." {
            return "", errors.New("UNSAFE_PATH")
        }
    }
    root = filepath.Clean(root)
    if root == "/" || root == home {
        return "", errors.New("UNSAFE_PATH")
    }
    uid := uint32(os.Geteuid())
    // Allow symlinks owned by current user or root (e.g. /root/autodl-tmp),
    // while rejecting symlinks owned by untrusted users or escaping to / or $HOME.
    for dir := root; dir != "/"; dir = filepath.Dir(dir) {
        var st unix.Stat_t
        err := unix.Lstat(dir, &st)
        if errors.Is(err, unix.ENOENT) {
            continue
        }
        if err != nil {
            return "", errors.New("WRITE_FAILED")
        }
        if st.Mode&unix.S_IFMT == unix.S_IFLNK {
            if st.Uid != uid && st.Uid != 0 {
                return "", errors.New("UNSAFE_PATH")
            }
            resolved, rErr := filepath.EvalSymlinks(dir)
            if rErr != nil || resolved == "/" || resolved == home {
                return "", errors.New("UNSAFE_PATH")
            }
            continue
        }
        if st.Mode&unix.S_IFMT != unix.S_IFDIR {
            return "", errors.New("UNSAFE_PATH")
        }
    }
    return root, nil
}

func initProject(root, project string) (string, error) {
    if !identifier.MatchString(project) {
        return "", errors.New("UNSAFE_PATH")
    }
    root, err := resolveSafeRoot(root)
    if err != nil {
        return "", err
    }
    if err := os.MkdirAll(root, 0700); err != nil {
        return "", errors.New("WRITE_FAILED")
    }
    if err := remotestate.Initialize(root, project); err != nil {
        return "", err
    }
    return root, nil
}

func lockProject(root string) (*os.File, error) {
    f, err := os.OpenFile(filepath.Join(root, ".loaf-project.lock"), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
    if err != nil {
        return nil, errors.New("WRITE_FAILED")
    }
    info, err := f.Stat()
    if err != nil || !info.Mode().IsRegular() {
        f.Close()
        return nil, errors.New("UNSAFE_PATH")
    }
    if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        f.Close()
        if errors.Is(err, unix.EWOULDBLOCK) {
            return nil, errors.New("PROJECT_BUSY")
        }
        return nil, errors.New("WRITE_FAILED")
    }
    return f, nil
}

func loadCacheState(root string) (*cacheState, error) {
    state, err := remotestate.Open(root, false)
    if err != nil {
        return nil, err
    }
    defer state.Close()
    complete, err := state.Sync()
    if err != nil || complete == nil {
        return nil, err
    }
    return &cacheState{wire.FormatVersion, *complete}, nil
}

func writeCacheState(root string, complete bool) error {
    state, err := remotestate.Open(root, true)
    if err != nil {
        return err
    }
    defer state.Close()
    return state.SetSync(complete)
}
