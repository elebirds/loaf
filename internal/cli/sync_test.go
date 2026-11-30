package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    sources "github.com/elebirds/loaf/internal/sync"
)

type fakeSyncer struct {
    Calls      int
    Target     config.Target
    ID, Remote string
    Plan       sources.Plan
    Batch      bool
    Err        error
}

func (*fakeSyncer) Upload(context.Context, config.Target, string, string, string, sources.UploadPlan, bool) (sources.Result, error) {
    panic("unexpected upload")
}

func (f *fakeSyncer) Sync(_ context.Context, target config.Target, id, remote string, plan sources.Plan, batch bool) (sources.Result, error) {
    f.Calls++
    f.Target, f.ID, f.Remote, f.Plan, f.Batch = target, id, remote, plan, batch
    return sources.Result{RemoteDir: "/home/researcher/project", ChangedFiles: 1}, f.Err
}

func TestSyncDryRunDoesNotConnectOrCreateState(t *testing.T) {
    o := fixture(t)
    if err := os.WriteFile(filepath.Join(o.CWD, "train.py"), []byte("print(1)\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(o.CWD, ".env"), []byte("secret"), 0600); err != nil {
        t.Fatal(err)
    }
    // No machine, SSH client, packaged runner, or saved project is needed.
    code, out, stderr := run(t, o, "sync", "--dry-run", "--json")
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    var response struct {
        OK   bool              `json:"ok"`
        Data client.SyncResult `json:"data"`
    }
    if json.Unmarshal([]byte(out), &response) != nil || !response.OK || !response.Data.DryRun || response.Data.SelectedFiles != 1 || response.Data.ChangedFiles != nil || len(response.Data.Files) != 1 || response.Data.Files[0].Path != "train.py" {
        t.Fatal(out)
    }
    if _, err := os.Stat(filepath.Dir(o.State.Path)); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("preview wrote state", err)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "sync", "--dry-run")
        if code != 0 || stderr != "" || !strings.Contains(out, "train.py") || !strings.Contains(out, ".env") || strings.Contains(out, "<no value>") {
            t.Fatal(code, out, stderr)
        }
        if lang == "zh-Hans" && !strings.Contains(out, "排除的路径及规则") {
            t.Fatal(out)
        }
    }
}

func TestCanceledPreviewReportsCancellationRatherThanSourceFailure(t *testing.T) {
    o := fixture(t)
    for _, lang := range []string{"en", "zh-Hans"} {
        ctx, cancel := context.WithCancel(context.Background())
        cancel()
        var out, diagnostic strings.Builder
        o.Out, o.Err = &out, &diagnostic
        code := execute(ctx, []string{"--lang", lang, "sync", "--dry-run", "--json"}, o)
        if code != 1 || diagnostic.Len() != 0 || !strings.Contains(out.String(), `"code":"SYNC_CANCELED"`) {
            t.Fatal(code, out.String(), diagnostic.String())
        }
    }
}

func TestSyncTargetPrecedenceAndStableProjectIdentity(t *testing.T) {
    o := fixture(t)
    syncer := &fakeSyncer{}
    o.Syncer = syncer
    for _, alias := range []string{"shared", "personal", "explicit"} {
        if code, out, stderr := run(t, o, "machine", "add", alias, "--ssh", alias, "--json"); code != 0 {
            t.Fatal(code, out, stderr)
        }
    }
    text := "target='shared'\nremote_dir='~/project space'\n[sync]\nexclude=['data/']\n[outputs]\npaths=['results']\n"
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(text), 0600); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"train.py", "data/skip.csv", "results/output.txt"} {
        file := filepath.Join(o.CWD, name)
        if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
            t.Fatal(err)
        }
        if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
            t.Fatal(err)
        }
    }
    originalID := ""
    for _, alias := range []string{"shared", "personal", "explicit"} {
        args := []string{"sync", "--json"}
        if alias == "personal" {
            if code, out, stderr := run(t, o, "machine", "use", alias, "--json"); code != 0 {
                t.Fatal(code, out, stderr)
            }
        }
        if alias == "explicit" {
            args = append(args, "--target", alias)
        }
        code, out, stderr := run(t, o, args...)
        if code != 0 || stderr != "" || syncer.Target.Destination != alias || !syncer.Batch || syncer.Remote != "~/project space" {
            t.Fatal(code, out, stderr, syncer)
        }
        if originalID == "" {
            originalID = syncer.ID
        }
        if syncer.ID != originalID || len(syncer.Plan.Files) != 1 {
            t.Fatal(syncer)
        }
    }
    root, _, err := config.Discover(context.Background(), o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    project, err := o.State.Existing(root)
    if err != nil || project.Target != "personal" {
        t.Fatal(project, err)
    }
    actual, err := os.ReadFile(filepath.Join(o.CWD, "loaf.toml"))
    if err != nil || string(actual) != text {
        t.Fatal("changed shared TOML", err)
    }
}

func TestSyncErrorsDoNotRenderSuccess(t *testing.T) {
    o := fixture(t)
    syncer := &fakeSyncer{Err: fault.New("PROJECT_BUSY", "sync_busy", nil)}
    o.Syncer = syncer
    if code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "lab", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "use", "lab", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "sync", "--json")
        if code != 1 || stderr != "" || !strings.Contains(out, `"ok":false`) || !strings.Contains(out, `"code":"PROJECT_BUSY"`) || strings.Contains(out, "Source cache synchronized") {
            t.Fatal(code, out, stderr)
        }
    }
    for _, args := range [][]string{{"sync", "extra", "--json"}, {"sync", "--dry-run=bad", "--json"}, {"sync", "--bad", "--json"}} {
        code, out, stderr := run(t, o, args...)
        if code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestSyncPolicyPrecedenceAndAppendOnlyExclusions(t *testing.T) {
    o := fixture(t)
    if err := os.MkdirAll(filepath.Dir(o.Config.ConfigFile), 0700); err != nil {
        t.Fatal(err)
    }
    global := "format_version = 1\n[sync]\nmode = 'update'\nrespect_gitignore = false\nexclude = ['global.py']\n"
    if err := os.WriteFile(o.Config.ConfigFile, []byte(global), 0600); err != nil {
        t.Fatal(err)
    }
    project := "[sync]\nmode = 'mirror'\nexclude = ['project.py']\n"
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(project), 0600); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"global.py", "project.py", "command.py", "ignored.py", ".env"} {
        if err := os.WriteFile(filepath.Join(o.CWD, name), []byte("data"), 0600); err != nil {
            t.Fatal(err)
        }
    }
    if err := os.WriteFile(filepath.Join(o.CWD, ".gitignore"), []byte("ignored.py\n"), 0600); err != nil {
        t.Fatal(err)
    }
    code, out, stderr := run(t, o, "sync", "--dry-run", "--exclude", "command.py", "--json")
    var response struct {
        Data client.SyncResult `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &response) != nil {
        t.Fatal(code, out, stderr)
    }
    p := response.Data.Policy
    if p.Mode != "mirror" || p.RespectGitignore || strings.Join(p.Exclude, ",") != "global.py,project.py,command.py" || len(response.Data.Files) != 2 {
        t.Fatal(out)
    }
    code, out, stderr = run(t, o, "sync", "--dry-run", "--mode", "update", "--respect-gitignore", "--json")
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &response) != nil || response.Data.Policy.Mode != "update" || !response.Data.Policy.RespectGitignore {
        t.Fatal(code, out, stderr)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "sync", "--dry-run", "--mode", "update")
        if code != 0 || stderr != "" || !strings.Contains(out, "update") || strings.Contains(out, "<no value>") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "sync", "--dry-run", "--mode", "typo", "--json")
        if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
            t.Fatal(code, out, stderr)
        }
    }
}

type cliSharedUploader struct {
    fakeSyncer
    plan          sources.UploadPlan
    target        config.Target
    sharedDir     string
    uploads       int
    batch         bool
    uploadFailure error
}

func (f *cliSharedUploader) Upload(_ context.Context, target config.Target, _, _, dir string, plan sources.UploadPlan, batch bool) (sources.Result, error) {
    f.uploads++
    f.plan, f.target, f.sharedDir, f.batch = plan, target, dir, batch
    return sources.Result{RemoteDir: "/remote/project", ChangedFiles: 1}, f.uploadFailure
}

func TestUploadSelectsLocalDataOfflineThenUsesSharedReceiver(t *testing.T) {
    o := fixture(t)
    uploader := &cliSharedUploader{}
    o.Syncer = uploader
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("shared_dirs = ['checkpoints/']\n[sync]\nmax_file_size = '3B'\nchecksum = true\n"), 0600); err != nil {
        t.Fatal(err)
    }
    source := "weights fixture.bin"
    local := filepath.Join(o.CWD, source)
    if err := os.WriteFile(local, []byte("test"), 0600); err != nil {
        t.Fatal(err)
    }
    wantPath, err := filepath.EvalSymlinks(local)
    if err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct {
        dest, code string
        wantExit   int
    }{{"other", "BAD_CONFIG", 2}, {"checkpoints", "SYNC_TOO_LARGE", 1}} {
        code, out, stderr := run(t, o, "upload", source, tc.dest, "--dry-run", "--json")
        if code != tc.wantExit || stderr != "" || !strings.Contains(out, `"code":"`+tc.code+`"`) {
            t.Fatal(code, out, stderr)
        }
    }
    args := []string{"upload", source, "checkpoints/", "--allow-large", "--checksum=false"}
    code, out, stderr := run(t, o, append(args, "--dry-run", "--json")...)
    var result struct {
        OK   bool
        Data client.UploadResult
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || !result.OK ||
        !result.Data.DryRun || result.Data.Checksum || result.Data.LocalPath != wantPath ||
        result.Data.SharedDir != "checkpoints" || result.Data.SelectedFiles != 1 || result.Data.SelectedBytes != 4 ||
        result.Data.Target != "" || result.Data.ChangedFiles != nil || uploader.uploads != 0 {
        t.Fatal(code, out, stderr, uploader)
    }
    if _, err := os.Stat(o.State.Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("upload preview created project state", err)
    }
    code, out, stderr = run(t, o, append(args, "--dry-run", "--lang=zh-Hans")...)
    if code != 0 || stderr != "" || !strings.Contains(out, "上传预览：") || !strings.Contains(out, source) || !strings.Contains(out, `"checkpoints"`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "fixture", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, append(args, "--target=lab", "--json")...)
    result.Data = client.UploadResult{}
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || !result.OK ||
        result.Data.DryRun || result.Data.Target != "lab" || result.Data.ProjectID == "" ||
        result.Data.RemoteDir != "/remote/project/shared/checkpoints" || deref(result.Data.ChangedFiles) != 1 ||
        uploader.uploads != 1 || uploader.Calls != 0 || !uploader.batch || uploader.target.Destination != "fixture" ||
        uploader.sharedDir != "checkpoints" || uploader.plan.Path != wantPath || uploader.plan.Checksum || uploader.plan.Bytes != 4 {
        t.Fatal(code, out, stderr, uploader)
    }
    code, out, stderr = run(t, o, "--lang", "en", "upload", source, "checkpoints", "--allow-large", "--checksum", "--target", "lab")
    if code != 0 || !strings.Contains(out, `Uploaded to lab:"/remote/project/shared/checkpoints"`) ||
        !strings.Contains(stderr, "Uploading") || !uploader.plan.Checksum {
        t.Fatal(code, out, stderr, uploader)
    }
    uploader.uploadFailure = fault.New("PROJECT_BUSY", "sync_busy", nil)
    code, out, stderr = run(t, o, append(args, "--target=lab")...)
    if code != 1 || out != "" || stderr == "" {
        t.Fatal("failed upload announced success", code, out, stderr)
    }
}

func TestSyncCancellationBeforeTransfer(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        for _, args := range [][]string{{"sync", "--dry-run", "--json"}, {"sync", "--target", "lab", "--json"}} {
            o := fixture(t)
            sender := &fakeSyncer{}
            o.Syncer, o.In = sender, noInput{t}
            out, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
            o.Out, o.Err = out, diagnostic
            ctx, cancel := context.WithCancel(context.Background())
            cancel()
            code := execute(ctx, append([]string{"--lang", language}, args...), o)
            var value envelope
            if err := json.Unmarshal(out.Bytes(), &value); err != nil || code != 1 || value.Error == nil || value.Error.Code != "SYNC_CANCELED" || diagnostic.Len() != 0 || sender.Calls != 0 {
                t.Fatal(args, code, out, diagnostic, sender, err)
            }
            if _, err := os.Stat(o.State.Path); !os.IsNotExist(err) {
                t.Fatal("canceled sync created state", err)
            }
        }
    }
}
