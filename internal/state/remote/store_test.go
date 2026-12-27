package remotestate

import (
    "database/sql"
    "fmt"
    "os"
    "path/filepath"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/testutil"
    "github.com/elebirds/loaf/internal/wire"
)

func fixture(t *testing.T) (string, *wire.RunRecord) {
    t.Helper()
    root := t.TempDir()
    if err := Initialize(root, "project", "1:2"); err != nil {
        t.Fatal(err)
    }
    return root, &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "run", Env: map[string]string{"TOKEN": "private"}}, Status: "starting", Phase: "copying", CreatedAt: time.Now().UTC()}
}

func TestPrivateReadOnlyAndUnknownSchema(t *testing.T) {
    root, _ := fixture(t)
    testutil.Private(t, Path(root), false)
    before, err := os.ReadDir(filepath.Dir(Path(root)))
    if err != nil {
        t.Fatal(err)
    }
    store, err := Open(root, false)
    if err != nil {
        t.Fatal(err)
    }
    if err := store.VerifyProject("project"); err != nil {
        t.Fatal(err)
    }
    if err := store.VerifyProject("other"); err == nil {
        t.Fatal("accepted foreign ownership")
    }
    if _, err := store.db.Exec("UPDATE ownership SET project_id = project_id"); err == nil {
        t.Fatal("writable read connection")
    }
    store.Close()
    after, _ := os.ReadDir(filepath.Dir(Path(root)))
    if len(before) != len(after) {
        t.Fatalf("read created sidecars: before=%v after=%v", before, after)
    }
    missing := filepath.Join(t.TempDir(), "missing")
    if _, err := Open(missing, true); err == nil {
        t.Fatal("opened missing project")
    }
    if _, err := os.Stat(missing); !os.IsNotExist(err) {
        t.Fatal("created project", err)
    }
    db, err := sql.Open("sqlite", Path(root))
    if err != nil {
        t.Fatal(err)
    }
    defer db.Close()
    for _, version := range []int{5, 6, 99} {
        if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
            t.Fatal(err)
        }
        if _, err := Open(root, true); err == nil || err.Error() != "BAD_FORMAT" {
            t.Fatal(err)
        }
        var saved int
        if err := db.QueryRow("PRAGMA user_version").Scan(&saved); err != nil || saved != version {
            t.Fatal("changed unsupported schema", saved, err)
        }
    }
}

func TestClaimTerminalAndCleanupAreDurable(t *testing.T) {
    root, r := fixture(t)
    s, err := Open(root, true)
    if err != nil {
        t.Fatal(err)
    }
    if err := s.CreateRun(r); err != nil {
        t.Fatal(err)
    }
    s.Close()
    s, err = Open(root, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    if err := s.CreateRun(r); err == nil || err.Error() != "RUN_EXISTS" {
        t.Fatal("reused claim", err)
    }
    if err := s.AcceptStop(r.Request.RunID, 50); err != nil {
        t.Fatal(err)
    }
    if err := s.AcceptStop(r.Request.RunID, 0); err != nil {
        t.Fatal(err)
    }
    grace, err := s.Stop(r.Request.RunID)
    if err != nil || grace == nil || *grace != 50 {
        t.Fatal(grace, err)
    }
    now := time.Now().UTC()
    r.Status = "succeeded"
    r.CompletedAt = &now
    r.ExitCode = new(0)
    if err := s.SaveRun(r); err != nil {
        t.Fatal(err)
    }
    r.Status = "running"
    if err := s.SaveRun(r); err == nil {
        t.Fatal("regressed terminal")
    }
    retained, err := s.Run(r.Request.RunID)
    if err != nil || retained.Status != "succeeded" {
        t.Fatal(retained, err)
    }
    receipt := &wire.CleanupReceipt{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: "project", RunID: r.Request.RunID, Summary: wire.Summary(retained), Device: 1, Inode: 2}
    if err := s.SaveCleanup(receipt); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Run(r.Request.RunID); err == nil || err.Error() != "RUN_NOT_FOUND" {
        t.Fatal(err)
    }
    if stop, err := s.Stop(r.Request.RunID); err != nil || stop != nil {
        t.Fatal(stop, err)
    }
    if err := s.CreateRun(r); err == nil || err.Error() != "RUN_EXISTS" {
        t.Fatal("cleanup released claim", err)
    }
    receipt.CleanedAt = &now
    if err := s.SaveCleanup(receipt); err != nil {
        t.Fatal(err)
    }
    got, err := s.Cleanup(r.Request.RunID)
    if err != nil || got.CleanedAt == nil || got.Summary.Status != "succeeded" {
        t.Fatal(got, err)
    }
}

func TestConcurrentClaimsHaveOneWinner(t *testing.T) {
    root, r := fixture(t)
    var wg sync.WaitGroup
    results := make(chan error, 8)
    for range 8 {
        wg.Go(func() {
            s, err := Open(root, true)
            if err == nil {
                err = s.CreateRun(r)
                s.Close()
            }
            results <- err
        })
    }
    wg.Wait()
    close(results)
    winners := 0
    for err := range results {
        if err == nil {
            winners++
        } else if err.Error() != "RUN_EXISTS" {
            t.Fatal(err)
        }
    }
    if winners != 1 {
        t.Fatal(winners)
    }
}

func TestInitializeRecoversStaleInitRunsReturnsErrorsAndCleanupDoesNotRegress(t *testing.T) {
    // Crash mid-init leaving staging dir + lock file must recover instead of bricking root.
    root := t.TempDir()
    parent := filepath.Dir(filepath.Dir(Path(root)))
    stage := filepath.Join(parent, "."+filepath.Base(root)+".init")
    if err := privatefs.MkdirAll(stage); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(parent, "."+filepath.Base(root)+".lock"), nil, 0600); err != nil {
        t.Fatal(err)
    }
    if err := Initialize(root, "project", "1:2"); err != nil {
        t.Fatalf("Initialize failed to recover stale staging artifacts: %v", err)
    }
    if _, err := os.Stat(stage); !os.IsNotExist(err) {
        t.Fatalf("stale init dir remained: %v", err)
    }

    // SaveCleanup must not regress status from 'cleaned' back to 'fenced'.
    s, err := Open(root, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    now := time.Now().UTC()
    cleaned := &wire.CleanupReceipt{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: "project", RunID: "r_clean", NoStartAt: &now, CleanedAt: &now}
    if err := s.SaveCleanup(cleaned); err != nil {
        t.Fatal(err)
    }
    staleFence := &wire.CleanupReceipt{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: "project", RunID: "r_clean", NoStartAt: &now}
    if err := s.SaveCleanup(staleFence); err != nil {
        t.Fatal(err)
    }
    var status string
    if err := s.db.QueryRow("SELECT status FROM runs WHERE run_id='r_clean'").Scan(&status); err != nil || status != "cleaned" {
        t.Fatalf("status regressed: %q err=%v", status, err)
    }

    // Run() must return VERSION_MISMATCH / BAD_FORMAT instead of silently skipping rows.
    rec := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "r_bad_ver"}, Status: "running", Phase: "command", CreatedAt: now}
    if err := s.CreateRun(rec); err != nil {
        t.Fatal(err)
    }
    if _, err := s.db.Exec(`UPDATE runs SET request=replace(request, '"version":"dev"', '"version":"incompatible-v0"') WHERE run_id='r_bad_ver'`); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Run("r_bad_ver"); err == nil || err.Error() != "VERSION_MISMATCH" {
        t.Fatalf("Run silently skipped incompatible version: %v", err)
    }

    rec2 := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "r_bad_id"}, Status: "running", Phase: "command", CreatedAt: now}
    if err := s.CreateRun(rec2); err != nil {
        t.Fatal(err)
    }
    if _, err := s.db.Exec(`UPDATE runs SET request=replace(request, '"run_id":"r_bad_id"', '"run_id":"r_wrong"') WHERE run_id='r_bad_id'`); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Run("r_bad_id"); err == nil || err.Error() != "BAD_FORMAT" {
        t.Fatalf("Run silently skipped mismatched run_id: %v", err)
    }
}

func TestMarkLostScrubsWebhookBearer(t *testing.T) {
    root, r := fixture(t)
    r.Status = "running"
    r.Request.WebhookURL = "https://hooks.example/loaf"
    r.Request.WebhookBearer = "secret-bearer"
    s, err := Open(root, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    if err := s.CreateRun(r); err != nil {
        t.Fatal(err)
    }
    if err := s.MarkLost(r.Request.RunID, "HOST_REBOOTED", time.Now().UTC()); err != nil {
        t.Fatal(err)
    }
    got, err := s.Run(r.Request.RunID)
    if err != nil || got.Status != "lost" || got.Reason != "HOST_REBOOTED" || got.Request.WebhookBearer != "" || got.Request.WebhookURL != "https://hooks.example/loaf" {
        t.Fatalf("MarkLost did not scrub bearer cleanly: %+v err=%v", got, err)
    }
}
