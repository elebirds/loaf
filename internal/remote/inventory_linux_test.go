package remote

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func TestInventoryIsBoundedReadOnlyAndRejectsEscapes(t *testing.T) {
    req, work := outputFixture(t)
    req.Depth = 1
    req.Limit = 3
    req.Outputs = append(req.Outputs, "missing")
    writeSource(t, work, "outputs/sub/deep/file", "deep")
    before, _ := recordBytes(filepath.Dir(work))
    inventory, err := Inventory(context.Background(), req)
    if err != nil || len(inventory.Entries) > 3 || inventory.Examined != len(inventory.Entries) || !inventory.Truncated {
        t.Fatal(inventory, err)
    }
    data, _ := json.Marshal(inventory)
    if strings.Contains(string(data), "must-not-leak") || strings.Contains(string(data), "metrics") {
        t.Fatal(string(data))
    }
    after, _ := recordBytes(filepath.Dir(work))
    if string(before) != string(after) {
        t.Fatal("changed record")
    }
    req.Depth = 20
    req.Limit = 1000
    inventory, err = Inventory(context.Background(), req)
    if err != nil || inventory.Truncated || len(inventory.Missing) != 1 || inventory.RootsExamined != 3 {
        t.Fatal(inventory, err)
    }
    if err := os.Symlink("../../outside", filepath.Join(work, "outputs/escape")); err != nil {
        t.Fatal(err)
    }
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "UNSAFE_PATH")
    _ = os.Remove(filepath.Join(work, "outputs/escape"))

    // Internal absolute symlink pointing inside work is allowed.
    if err := os.Symlink(filepath.Join(work, "checkpoints/model.bin"), filepath.Join(work, "outputs/latest-abs")); err != nil {
        t.Fatal(err)
    }
    inventory, err = Inventory(context.Background(), req)
    if err != nil {
        t.Fatalf("internal absolute symlink rejected: %v", err)
    }
    foundLink := false
    for _, entry := range inventory.Entries {
        if entry.Path == "outputs/latest-abs" && entry.Type == "symlink" {
            foundLink = true
            break
        }
    }
    if !foundLink {
        t.Fatalf("missing symlink entry in inventory: %+v", inventory.Entries)
    }

    // Absolute symlink escaping outside work is rejected.
    outside := t.TempDir()
    writeSource(t, outside, "secret.txt", "nope")
    if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(work, "outputs/abs-escape")); err != nil {
        t.Fatal(err)
    }
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "UNSAFE_PATH")
    _ = os.Remove(filepath.Join(work, "outputs/abs-escape"))

    // Symlink resolving to a FIFO inside work must be rejected.
    if err := unix.Mkfifo(filepath.Join(work, "checkpoints/fifo"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.Symlink(filepath.Join(work, "checkpoints/fifo"), filepath.Join(work, "outputs/fifo-link")); err != nil {
        t.Fatal(err)
    }
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "UNSAFE_PATH")
    _ = os.Remove(filepath.Join(work, "outputs/fifo-link"))
    _ = os.Remove(filepath.Join(work, "checkpoints/fifo"))

    req.Outputs = []string{"../escape"}
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "UNSAFE_PATH")
}
func TestInventoryUnknownMissingAndCleanedDoNotCreateDirectories(t *testing.T) {
    req, _ := outputFixture(t)
    req.Depth = 2
    req.Limit = 20
    _ = os.RemoveAll(filepath.Join(req.Root, "runs"))
    _, err := Inventory(context.Background(), req)
    expectCode(t, err, "RUN_NOT_FOUND")
    if _, err := os.Stat(filepath.Join(req.Root, "runs")); !os.IsNotExist(err) {
        t.Fatal("created runs", err)
    }
    req.Version = "old"
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "VERSION_MISMATCH")
    req.Version = wire.Version
    req.Limit = 0
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "BAD_REQUEST")
}

func TestInventoryRejectsUnknownStoredRequestFormat(t *testing.T) {
    req, work := outputFixture(t)
    req.Depth = 2
    req.Limit = 20
    dir := filepath.Dir(work)
    record, err := read(dir)
    if err != nil {
        t.Fatal(err)
    }
    record.Request.FormatVersion = 99
    if err := seedRecord(dir, record); err != nil {
        t.Fatal(err)
    }
    before, _ := recordBytes(dir)
    _, err = Inventory(context.Background(), req)
    expectCode(t, err, "BAD_FORMAT")
    after, _ := recordBytes(dir)
    if string(after) != string(before) {
        t.Fatal("unknown record changed")
    }
}
