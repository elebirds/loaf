package integration

import (
    "context"
    "database/sql"
    "path"
    "strings"

    "github.com/elebirds/loaf/internal/ssh"
    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
)

func stateDir(root string) string { return wire.ProjectStateDir(root) }

// managedRemote installs only a fresh control database for low-level runner
// fixtures. End-to-end CLI tests initialize through the real receiver instead.
func (f *fixture) managedRemote(root string) {
    f.t.Helper()
    local := f.t.TempDir()
    if err := remotestate.Initialize(local, "project", "1:2"); err != nil {
        f.t.Fatal(err)
    }
    database, err := sql.Open("sqlite", remotestate.Path(local))
    if err != nil {
        f.t.Fatal(err)
    }
    if _, err := database.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
        f.t.Fatal(err)
    }
    database.Close()
    f.shell(`set -eu; umask 077; mkdir -p "$1" "$2/cache"; stat -c '%d:%i -' "$1" > "$2/checkout"`, root, stateDir(root))
    remotePath := path.Join(stateDir(root), "state.sqlite3")
    command(f.t, "docker", "cp", remotestate.Path(local), f.id+":"+remotePath)
    command(f.t, "docker", "exec", f.id, "chown", "researcher:researcher", remotePath)
    command(f.t, "docker", "exec", f.id, "chmod", "0600", remotePath)
}

func (f *fixture) prepareRun(ctx context.Context, runner, root, projectID, runID string) {
    f.t.Helper()
    sender := ssh.Rsync{Client: f.client, Binary: f.client.RsyncBinary}
    if _, err := sender.Sync(ctx, f.target, runner, f.t.TempDir(), ssh.SyncInput{Root: root, ProjectID: projectID, RunID: runID}, true); err != nil {
        f.t.Fatalf("prepareRun(%s): %v", runID, err)
    }
}

func (f *fixture) remoteSQL(root, query string) string {
    f.t.Helper()
    // Observers may open while a writer briefly holds the WAL recovery lock.
    // Bound that wait instead of treating a transient lock as a test failure.
    return f.shell(`sqlite3 -readonly -cmd '.timeout 1000' "$1/state.sqlite3" "$2"`, stateDir(root), query)
}

func (f *fixture) remoteRecord(root, id string) string {
    f.t.Helper()
    query := `SELECT json_object('format_version',format_version,'request',json(request),'status',status,'phase',phase,'created_at',created_at,'completed_at',completed_at,'supervisor_pid',supervisor_pid,'supervisor_start',supervisor_start,'boot_id',boot_id,'child_pid',child_pid,'exit_code',exit_code,'signal',signal,'reason',reason,'copy_millis',copy_millis,'stop_grace_millis',stop_grace_millis) FROM runs WHERE run_id='` + strings.ReplaceAll(id, "'", "''") + `'`
    return f.remoteSQL(root, query)
}
