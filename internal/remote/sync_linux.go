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
    "time"

    "github.com/elebirds/loaf/internal/filelock"
    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

// Receive is the rsync-path wrapper. stdin/stdout belong entirely to rsync;
// only fixed project context is passed in argv, never in the transport stream.
func Receive(in io.Reader, out, diagnostic io.Writer, args []string) int {
    return receiveExit(diagnostic, receive(in, out, diagnostic, args))
}

// UploadReceive is the separate no-delete receiver for declared shared mounts.
func UploadReceive(in io.Reader, out, diagnostic io.Writer, args []string) int {
    return receiveExit(diagnostic, uploadReceive(in, out, diagnostic, args))
}

func receiveExit(diagnostic io.Writer, err error) int {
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
    push := native[0] == "--push"
    if push {
        native = native[1:]
    }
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
    return updateCache(ctx, args[1], args[2], func(root, cache string, lock *activityLock) error {
        argv[len(argv)-1] = cache + "/"
        if err := receiveRsync(ctx, in, out, diagnostic, "", argv, lock); err != nil || !push {
            return err
        }
        // Publish precisely this transfer before releasing the project lock.
        // Only the private cache is a mirror. Preserve remote-only files and
        // never follow a directory link in the editable tree.
        checkout, directoryID, err := openCheckout(root)
        if err != nil {
            return err
        }
        defer checkout.Close()
        publish := []string{"-rltc", "--executability", "--safe-links",
            "--exclude=/.loaf", "--", cache + "/", "./"}
        dir := fmt.Sprintf("/proc/self/fd/%d", checkout.Fd())
        if err := receiveRsync(ctx, nil, io.Discard, diagnostic, dir, publish, lock); err != nil {
            return errors.New("PUSH_FAILED")
        }
        if err := remotestate.MarkPushed(root, directoryID, args[2]); err != nil {
            return errors.New("PUSH_FAILED")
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

func receiveRsync(ctx context.Context, in io.Reader, out, diagnostic io.Writer, dir string, argv []string, lock *activityLock) error {
    cmd := exec.CommandContext(ctx, "rsync", argv...)
    cmd.Dir = dir
    cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, diagnostic
    cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
    // Retain both locks until the receiver exits, even if its wrapper dies.
    cmd.ExtraFiles = lock.files()
    cmd.Cancel = func() error {
        err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
        if errors.Is(err, syscall.ESRCH) {
            return os.ErrProcessDone
        }
        return err
    }
    if err := cmd.Run(); err != nil || ctx.Err() != nil {
        return errors.New("TRANSFER_FAILED")
    }
    return nil
}

func uploadReceive(in io.Reader, out, diagnostic io.Writer, args []string) error {
    if len(args) < 9 || args[4] != "--" {
        return errors.New("BAD_RECEIVER")
    }
    if !wire.CompatibleVersion(wire.Version, args[0]) {
        return errors.New("VERSION_MISMATCH")
    }
    shared := args[3]
    if !wire.ValidSharedDir(shared) {
        return errors.New("UNSAFE_PATH")
    }
    native := args[5:]
    if native[0] != "--server" || native[len(native)-2] != "." || native[len(native)-1] != "shared" {
        return errors.New("BAD_RECEIVER")
    }
    for _, option := range native[1 : len(native)-2] {
        if !validUploadOption(option) {
            return errors.New("BAD_RECEIVER")
        }
    }
    root, err := initProject(args[1], args[2])
    if err != nil {
        return err
    }
    lock, err := lockProject(root) // Includes the shared machine activity lock.
    if err != nil {
        return err
    }
    defer lock.Close()
    project, _, err := openCheckout(root)
    if err != nil {
        return err
    }
    defer project.Close()
    target, err := openSharedDirectory(project, shared)
    if err != nil {
        return err
    }
    defer target.Close()
    // Anchor the receiver in the opened directory rather than re-resolving a
    // pathname that could be replaced while starting the native process.
    dir := fmt.Sprintf("/proc/self/fd/%d", target.Fd())
    argv := slices.Clone(native[:len(native)-2])
    if !slices.Contains(argv, "--safe-links") {
        argv = append(argv, "--safe-links")
    }
    argv = append(argv, ".", "./")
    ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
    defer cancel()
    return receiveRsync(ctx, in, out, diagnostic, dir, argv, lock)
}

func openSharedDirectory(parent *os.File, name string) (*os.File, error) {
    parentFD := int(parent.Fd())
    if err := unix.Mkdirat(parentFD, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
        return nil, errors.New("WRITE_FAILED")
    }
    fd, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
    if err != nil {
        if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
            return nil, errors.New("UNSAFE_PATH")
        }
        return nil, errors.New("WRITE_FAILED")
    }
    return os.NewFile(uintptr(fd), name), nil
}

func validUploadOption(option string) bool {
    switch option {
    case "--dirs", "--safe-links", "--log-format=%i":
        return true
    }
    if !strings.HasPrefix(option, "-") || len(option) < 2 {
        return false
    }
    // GNU rsync appends an internal -e protocol capability string; openrsync
    // sends separate short flags. Neither may pass other receiver options.
    flags, capabilities, hasCapabilities := strings.Cut(option[1:], "e")
    for _, flag := range flags {
        if !strings.ContainsRune("rlptc", flag) {
            return false
        }
    }
    if hasCapabilities {
        if !strings.HasPrefix(capabilities, ".") {
            return false
        }
        for _, c := range capabilities[1:] {
            if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
                return false
            }
        }
    }
    return flags != "" || hasCapabilities
}

func updateCache(ctx context.Context, root, project string, receive func(string, string, *activityLock) error, afterSync func(string) error, guards ...func(string) error) error {
    root, err := initProject(root, project)
    if err != nil {
        return err
    }
    lock, err := acquireProject(ctx, root, 2*time.Minute)
    if err != nil {
        return err
    }
    defer lock.Close()
    for _, guard := range guards {
        if err := guard(root); err != nil {
            return err
        }
    }
    cache := filepath.Join(wire.ProjectStateDir(root), "cache")
    if err := os.Mkdir(cache, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
        return errors.New("WRITE_FAILED")
    }
    info, err := os.Lstat(cache)
    if err != nil || !info.IsDir() {
        return errors.New("UNSAFE_PATH")
    }
    // A run may only copy the result of this transfer while the lock is held.
    if err := receive(root, cache, lock); err != nil {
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

// ensureSharedDirs mounts project directories in the run via relative links. Conflicting files,
// non-empty directories, or different symlinks fail instead of being ignored.
func ensureSharedDirs(projectRoot, workDir string, dirs []string) error {
    // A queued task may have waited while the checkout was moved.
    project, _, err := openCheckout(projectRoot)
    if err != nil {
        return err
    }
    defer project.Close()
    for _, rel := range dirs {
        if !wire.ValidSharedDir(rel) {
            return errors.New("UNSAFE_PATH")
        }
        shared, err := openSharedDirectory(project, rel)
        if err != nil {
            return err
        }
        shared.Close()
        target := filepath.Join(projectRoot, rel)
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
    // Do not recreate a missing checkout beside an existing binding.
    if _, err := os.Lstat(wire.ProjectStateDir(root)); errors.Is(err, os.ErrNotExist) {
        if err := os.MkdirAll(root, 0700); err != nil {
            return "", errors.New("WRITE_FAILED")
        }
    }
    var st unix.Stat_t
    if unix.Lstat(root, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
        return "", errors.New("UNSAFE_PATH")
    }
    if err := remotestate.Initialize(root, project, checkoutID(st)); err != nil {
        return "", err
    }
    return root, nil
}

func checkoutID(st unix.Stat_t) string { return fmt.Sprintf("%d:%d", st.Dev, st.Ino) }

// Pin the verified directory across the rsync invocation.
func openCheckout(root string) (*os.File, string, error) {
    dir, err := os.OpenFile(root, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
    if err != nil {
        return nil, "", errors.New("UNSAFE_PATH")
    }
    var st unix.Stat_t
    if unix.Fstat(int(dir.Fd()), &st) != nil {
        dir.Close()
        return nil, "", errors.New("UNSAFE_PATH")
    }
    id := checkoutID(st)
    if err := remotestate.CheckCheckout(root, id); err != nil {
        dir.Close()
        return nil, "", err
    }
    return dir, id, nil
}

func lockProject(root string) (*activityLock, error) {
    return acquireProject(context.Background(), root, 0)
}

func acquireProject(ctx context.Context, root string, wait time.Duration) (*activityLock, error) {
    f, err := filelock.Acquire(ctx, filepath.Join(wire.ProjectStateDir(root), "project.lock"), wait)
    if err != nil {
        if errors.Is(err, filelock.ErrBusy) {
            return nil, errors.New("PROJECT_BUSY")
        }
        return nil, errors.New("WRITE_FAILED")
    }
    activity, err := lockMachineActivity(false)
    if err != nil {
        f.Close()
        if errors.Is(err, unix.EWOULDBLOCK) {
            return nil, errors.New("PROJECT_BUSY")
        }
        return nil, errors.New("WRITE_FAILED")
    }
    return &activityLock{File: f, machine: activity}, nil
}
