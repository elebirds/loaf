package client

import (
    "context"
    "errors"
    "os"
    "path"
    "path/filepath"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
)

type uploadTransfer struct {
    t       *testing.T
    calls   int
    req     ssh.UploadInput
    local   string
    checked string
}

func (s *uploadTransfer) Check(_ context.Context, target config.Target, root string, batch bool) (ssh.Report, error) {
    if target.Destination != "fixture" || !batch {
        s.t.Fatal(target, batch)
    }
    s.checked = root
    return ssh.Report{RemoteDir: root, RunnerPath: "/verified/runner", RunnerVerified: true}, nil
}

func (*uploadTransfer) Sync(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error) {
    return ssh.Transfer{}, errors.New("upload used the cache receiver")
}

func (s *uploadTransfer) Upload(_ context.Context, target config.Target, runner, name string, in ssh.UploadInput, batch bool) (ssh.Transfer, error) {
    if runner != "/verified/runner" || target.Destination != "fixture" || !batch {
        s.t.Fatal(runner, target, batch)
    }
    s.calls++
    s.local, s.req = name, in
    return ssh.Transfer{ChangedFiles: 1}, nil
}

func TestUploadValidatesLocallyThenTransfersOnlyToDeclaredMount(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("shared_dirs=['data/']\n[sync]\nmax_file_size='5B'\nmax_total_size='9B'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    dir := filepath.Join(root, "input folder")
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(dir, "weight"), []byte("12345"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(dir, "index"), []byte("6789"), 0600); err != nil {
        t.Fatal(err)
    }
    state := local.New(t.TempDir())
    t.Cleanup(func() { state.Close() })
    transport := &uploadTransfer{t: t}
    c := Projects{State: state, CWD: root, Settings: config.Global{
        Targets: map[string]config.Target{"lab": {Destination: "fixture", RemoteBase: "/remote/projects"}},
    }, Syncer: sources.Service{Check: transport, Send: transport}}
    preview, err := c.Upload(t.Context(), UploadInput{LocalPath: "input folder", SharedDir: "data/", Checksum: new(true), DryRun: true}, nil)
    if err != nil || !preview.DryRun || preview.SharedDir != "data" || preview.SelectedFiles != 2 || preview.SelectedBytes != 9 || !preview.Checksum || preview.ChangedFiles != nil {
        t.Fatalf("preview: %+v %v", preview, err)
    }
    for _, in := range []UploadInput{
        {LocalPath: "input folder", SharedDir: "../data"},
        {LocalPath: "input folder", SharedDir: "/data"},
        {LocalPath: "input folder", SharedDir: "other"},
        {LocalPath: "input folder", SharedDir: "data/../data"},
        {LocalPath: "missing", SharedDir: "data"},
    } {
        var f *fault.Error
        if _, err := c.Upload(t.Context(), in, nil); !errors.As(err, &f) || f.Code != "BAD_CONFIG" {
            t.Fatalf("accepted %+v: %v", in, err)
        }
    }
    if err := os.WriteFile(filepath.Join(dir, "extra"), []byte("!"), 0600); err != nil {
        t.Fatal(err)
    }
    var f *fault.Error
    if _, err := c.Upload(t.Context(), UploadInput{LocalPath: dir, SharedDir: "data", DryRun: true}, nil); !errors.As(err, &f) || f.Code != "SYNC_TOO_LARGE" {
        t.Fatalf("total upload guardrail: %v", err)
    }
    if err := os.WriteFile(filepath.Join(dir, "weight"), []byte("123456"), 0600); err != nil {
        t.Fatal(err)
    }
    if _, err := c.Upload(t.Context(), UploadInput{LocalPath: filepath.Join(dir, "weight"), SharedDir: "data"}, nil); !errors.As(err, &f) || f.Code != "SYNC_TOO_LARGE" {
        t.Fatalf("single-file upload guardrail: %v", err)
    }
    if transport.checked != "" || transport.calls != 0 {
        t.Fatal("preview or validation reached SSH")
    }
    if _, err := os.Stat(state.Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatalf("preview or validation wrote local state: %v", err)
    }
    result, err := c.Upload(t.Context(), UploadInput{
        LocalPath: "input folder", SharedDir: "data", Target: new("lab"), Checksum: new(false), AllowLarge: true, Policy: CallPolicy{Batch: true},
    }, nil)
    if err != nil || transport.calls != 1 || !transport.req.Directory || transport.req.SharedDir != "data" || transport.req.Checksum ||
        result.ProjectID == "" || result.Target != "lab" || result.ChangedFiles == nil || *result.ChangedFiles != 1 ||
        transport.checked != (config.Project{Root: root, ID: result.ProjectID}).RemoteDir("/remote/projects") || result.RemoteDir != path.Join(transport.checked, "data") ||
        result.SelectedFiles != 3 || result.SelectedBytes != 11 || transport.local != preview.LocalPath {
        t.Fatalf("transfer: %+v; request: %+v; %v", result, transport.req, err)
    }
}

func TestUploadRejectsBrokenAndEscapingLinks(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("shared_dirs=['data']"), 0600); err != nil {
        t.Fatal(err)
    }
    dir := filepath.Join(root, "source")
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"source/inside", "outside"} {
        if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte("x"), 0600); err != nil {
            t.Fatal(err)
        }
    }
    link := filepath.Join(dir, "link")
    if err := os.Symlink("inside", link); err != nil {
        t.Skipf("creating symlinks is unavailable: %v", err)
    }
    c := Projects{CWD: root}
    input := UploadInput{LocalPath: dir, SharedDir: "data", DryRun: true}
    result, err := c.Upload(t.Context(), input, nil)
    if err != nil || result.SelectedFiles != 2 || result.SelectedBytes != 1 {
        t.Fatalf("portable safe link rejected: %+v %v", result, err)
    }
    for _, target := range []string{"missing", "../outside", filepath.Join(dir, "inside")} {
        if err := os.Remove(link); err != nil {
            t.Fatal(err)
        }
        if err := os.Symlink(target, link); err != nil {
            t.Fatal(err)
        }
        var f *fault.Error
        if _, err := c.Upload(t.Context(), input, nil); !errors.As(err, &f) || f.Code != "BAD_CONFIG" || f.Message != "upload_unsafe_link" {
            t.Fatalf("unsafe link to %q accepted: %v", target, err)
        }
    }
}
