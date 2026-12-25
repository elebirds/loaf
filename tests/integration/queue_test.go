package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "os"
    "os/exec"
    "path/filepath"
    "slices"
    "strconv"
    "strings"
    "testing"
    "time"

    application "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

// Each project has a separate working directory but shares the host's machine
// settings and run index. A waiting process stands in for each paused session.
func TestSingleSlotProjectHandoff(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    home := stopProject(t, f)
    queueCLI(t, home, "enable", "--gpus", "0")
    if code, out := cli(t, home, "machine", "add", "alias", "--ssh", "ssh -F "+ssh.Quote(f.config)+" fixture", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
    defer cancel()
    commandFor := func(project string, args ...string) *exec.Cmd {
        cmd := stopCLICommand(ctx, home, args...)
        cmd.Dir = project
        return cmd
    }
    const program = `set -eu
echo ready > ready
while [ ! -f "$HOME/release-$1" ]; do sleep .05; done
mkdir -p outputs
printf '%s:%s' "$1" "$CUDA_VISIBLE_DEVICES" > outputs/result.txt`
    submit := func(project, name string) execution.View {
        t.Helper()
        alias := "lab"
        if name == "second" {
            alias = "alias"
        }
        out, err := commandFor(project, "run", "--target", alias, "--json", "--", "/bin/sh", "-c", program, "_", name).Output()
        var reply struct{ Data execution.View }
        if err != nil || json.Unmarshal(out, &reply) != nil || reply.Data.Submission != "queued" || reply.Data.ID == "" {
            t.Fatalf("submit %s: %v %s", name, err, out)
        }
        return reply.Data
    }
    // The host only knows the session and run ID. Its workspace is unrelated.
    host := t.TempDir()
    sourceFile(t, host, "loaf.toml", "[invalid")
    type completion struct {
        session string
        out     []byte
        err     error
    }
    done := make(chan completion, 3)
    observe := func(session, id string) {
        t.Helper()
        cmd := commandFor(host, "wait", id, "--pull", "--into", "results", "--json")
        var out bytes.Buffer
        cmd.Stdout = &out
        if err := cmd.Start(); err != nil {
            t.Fatal(err)
        }
        go func() {
            err := cmd.Wait()
            done <- completion{session, out.Bytes(), err}
        }()
    }
    receive := func(session, id string) execution.View {
        t.Helper()
        event := <-done
        var reply struct{ Data execution.View }
        if event.err != nil || event.session != session || json.Unmarshal(event.out, &reply) != nil ||
            reply.Data.ID != id {
            t.Fatalf("expected %s in %s, got %s: %v %s", id, session, event.session, event.err, event.out)
        }
        return reply.Data
    }
    a, b := t.TempDir(), t.TempDir()
    sourceFile(t, b, "loaf.toml", "[run]\n")
    first := submit(a, "first")
    waitRunFile(t, f, first, "work/ready")
    queueCLI(t, home, "pause")
    second := submit(b, "second")
    direct := runCLI(t, home, "run", "--direct", "--wait", "--timeout", "10s", "--json", "--", "/bin/true")
    if direct.QueueRequestID != "" || direct.Status != "succeeded" {
        t.Fatal(direct)
    }
    if s := queueCLI(t, home, "list").Status; !s.Paused || s.Queued != 1 || s.Reserved != 1 {
        t.Fatal("direct run changed shared queue", s)
    }
    if code, out := cli(t, home, "queue", "disable", "--json"); code == 0 || !bytes.Contains(out, []byte("QUEUE_CAPACITY_BUSY")) {
        t.Fatal(code, string(out))
    }
    queueCLI(t, home, "resume")
    if s := queueCLI(t, home, "list").Status; s.Reserved != 1 || s.Queued != 1 || first.RemoteDir == second.RemoteDir {
        t.Fatalf("expected one shared slot and isolated roots: %+v", s)
    }
    // Interrupt one observer while another reaches its deadline. Neither owns B.
    observer := commandFor(host, "wait", second.ID, "--json")
    var canceled bytes.Buffer
    observer.Stdout = &canceled
    if err := observer.Start(); err != nil {
        t.Fatal(err)
    }
    out, err := commandFor(host, "wait", second.ID, "--pull", "--into", "results", "--timeout", "1s", "--json").Output()
    var pending struct {
        Data struct {
            execution.View
            TimedOut bool `json:"timed_out"`
        }
    }
    if err == nil || json.Unmarshal(out, &pending) != nil || !pending.Data.TimedOut || pending.Data.ID != second.ID || pending.Data.Pull != nil {
        t.Fatalf("expected B to remain pending: %v %s", err, out)
    }
    if err := interruptCommand(t, observer); err != nil {
        t.Fatal(err)
    }
    if err := observer.Wait(); err == nil || !bytes.Contains(canceled.Bytes(), []byte("OBSERVATION_CANCELED")) || !bytes.Contains(canceled.Bytes(), []byte(second.ID)) {
        t.Fatalf("interrupted wait lost B: %v %s", err, canceled.String())
    }
    observe("A", first.ID)
    observe("B", second.ID)
    finish := func(session, name, id string) {
        t.Helper()
        f.shell(`touch "$HOME/release-$1"`, name)
        result := receive(session, id)
        if result.Status != "succeeded" || result.Pull == nil || result.Pull.RunID != id || len(result.Pull.MissingPaths) != 0 {
            t.Fatalf("missing successful pull: %+v", result)
        }
        data, err := os.ReadFile(filepath.Join(host, "results", id, "outputs", "result.txt"))
        if err != nil || string(data) != name+":0" {
            t.Fatalf("wrong result for %s: %q %v", id, data, err)
        }
    }
    finish("A", "first", first.ID)
    waitRunFile(t, f, second, "work/ready")

    // Remove only this fixture's prepared record before dispatch. No
    // Supervisor will exist to send a completion webhook.
    failed := submit(a, "missing")
    f.shell(`sqlite3 "$1/.loaf-control-v3/state.sqlite3" "$2"`, failed.RemoteDir,
        "DELETE FROM runs WHERE phase='prepared' AND run_id='"+failed.ID+"'")
    third, fourth := submit(t.TempDir(), "third"), submit(t.TempDir(), "fourth")
    observe("C", third.ID)
    observe("D", fourth.ID)
    finish("B", "second", second.ID)
    observe("E", failed.ID)
    if v := receive("E", failed.ID); v.Status != "failed" || v.Reason != "RUN_NOT_FOUND" || v.ExitCode != nil || v.Pull != nil {
        t.Fatalf("did not receive the pre-launch failure: %+v", v)
    }
    waitRunFile(t, f, third, "work/ready")
    finish("C", "third", third.ID)
    waitRunFile(t, f, fourth, "work/ready")
    finish("D", "fourth", fourth.ID)
    wait(t, 5*time.Second, func() bool { return queueCLI(t, home, "list").Status.Reserved == 0 })
    if s := queueCLI(t, home, "disable").Status; s.Slots != 0 {
        t.Fatal(s)
    }
    after := runCLI(t, home, "run", "--wait", "--timeout", "10s", "--json", "--", "/bin/true")
    if after.QueueRequestID != "" || after.Status != "succeeded" {
        t.Fatal(after)
    }

}

func TestQueueFIFOAndLifecycle(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    projA, projB := stopProject(t, f), stopProject(t, f)
    enabled := queueCLI(t, projA, "enable", "--slots", "2", "--gpus", "0,1")
    if enabled.Status.Slots != 2 || enabled.Status.GPUsPerSlot != 1 ||
        !slices.Equal(enabled.Status.GPUs, []string{"0", "1"}) || !enabled.Status.CoordinatorRunning {
        t.Fatalf("wrong default GPU capacity: %+v", *enabled.Status)
    }

    // Interleave project admissions. The first two runs hold both slots until
    // the queue and per-run logs have been queried from the other client.
    projects := []string{projA, projB}
    tags := []string{"sweep-a", "sweep-b"}
    var runs [6]execution.View
    const program = `set -eu
if [ "$2" = gated ]; then
    printf 'ready\n' > ready
    while [ ! -f "$HOME/fifo-release" ]; do sleep .05; done
fi
mkdir -p outputs
printf '%s:%s\n' "$1" "$CUDA_VISIBLE_DEVICES" > outputs/result.txt`
    for i := range runs {
        gate := "open"
        if i < 2 {
            gate = "gated"
        }
        args := []string{"run", "--tag", tags[i%2], "--json"}
        runs[i] = runCLI(t, projects[i%2], append(args, "--", "/bin/sh", "-c", program, "_", strconv.Itoa(i), gate)...)
        if runs[i].QueueRequestID == "" {
            t.Fatalf("job %d lacks queue identity: %+v", i, runs[i])
        }
    }
    waitRunFile(t, f, runs[0], "work/ready")
    waitRunFile(t, f, runs[1], "work/ready")
    if runs[0].RemoteDir == runs[1].RemoteDir {
        t.Fatalf("the projects share a remote work root: %s", runs[0].RemoteDir)
    }

    listed := queueCLI(t, projB, "list")
    if listed.Status.Reserved != 2 || listed.Status.Queued != 4 || listed.Status.TargetID != enabled.Status.TargetID {
        t.Fatalf("clients did not share two reservations and four queued runs: %+v", *listed.Status)
    }
    pending := make(map[string]queue.Request)
    for _, request := range listed.Requests {
        if request.State == "queued" {
            pending[request.RunID] = request
        }
    }
    if len(pending) != 4 {
        t.Fatalf("wrong queued requests: %+v", pending)
    }
    for i, run := range runs[2:] {
        request := pending[run.ID]
        if request.ID != run.QueueRequestID || request.Position == nil || *request.Position != i+1 ||
            request.Ahead == nil || *request.Ahead != i {
            t.Fatalf("queued request %s: want position=%d ahead=%d, got %+v", run.QueueRequestID, i+1, i, request)
        }
    }
    logs := runCLI(t, projA, "logs", runs[2].ID, "--json")
    if logs.Status != "queued" || logs.Reason != "" || logs.QueueState() != "queued" ||
        logs.Queue.Position == nil || *logs.Queue.Position != 1 || logs.Queue.Ahead == nil || *logs.Queue.Ahead != 0 {
        t.Fatalf("logs did not report the undispatched run and its position: %+v", logs)
    }

    canceledRun := runCLI(t, projA, "run", "--json", "--", "/bin/sh", "-c", `touch "$HOME/canceled-run-started"`)
    canceled := runCLI(t, projA, "stop", canceledRun.ID, "--json")
    if canceledRun.QueueRequestID == "" || canceled.Status != "stopped" || canceled.Reason != "QUEUE_CANCELED" {
        t.Fatalf("stop did not cancel the pending admission: %+v", canceled)
    }
    clean := func(id string) {
        t.Helper()
        code, out := cli(t, projA, "clean", id, "--yes", "--json")
        var result struct {
            Data application.CleanBatch `json:"data"`
        }
        if code != 0 || json.Unmarshal(out, &result) != nil || len(result.Data.Runs) != 1 || !result.Data.Runs[0].Cleaned {
            t.Fatalf("clean %s: exit=%d %s", id, code, out)
        }
    }
    clean(canceledRun.ID)

    f.shell(`touch "$HOME/fifo-release"`)
    for i, project := range projects {
        code, out := cli(t, project, "wait", runs[i].ID, runs[i+2].ID, runs[i+4].ID, "--pull", "--timeout", "30s", "--json")
        var waited struct {
            Data execution.WaitResult `json:"data"`
        }
        if code != 0 || json.Unmarshal(out, &waited) != nil || waited.Data.TimedOut ||
            waited.Data.Selected != 3 || waited.Data.Completed != 3 || len(waited.Data.Runs) != 3 {
            t.Fatalf("%s did not complete and pull its batch: exit=%d out=%s", tags[i], code, out)
        }
        expected := make(map[string]int)
        for j := i; j < len(runs); j += len(projects) {
            expected[runs[j].ID] = j
        }
        for _, view := range waited.Data.Runs {
            j, ok := expected[view.ID]
            if !ok || view.Status != "succeeded" || view.ExitCode == nil || *view.ExitCode != 0 ||
                view.Pull == nil || view.Pull.Destination == "" {
                t.Fatalf("%s did not pull its own successful run: %+v", tags[i], view)
            }
            delete(expected, view.ID)
            file := filepath.Join(project, "loaf-results", view.ID, "outputs", "result.txt")
            payload, err := os.ReadFile(file)
            marker, gpu, found := strings.Cut(strings.TrimSpace(string(payload)), ":")
            if err != nil || !found || marker != strconv.Itoa(j) || (gpu != "0" && gpu != "1") {
                t.Fatalf("%s: expected job %d and one GPU (0 or 1), got %q (%v)", file, j, payload, err)
            }
            if j < 2 && gpu != strconv.Itoa(j) {
                t.Fatalf("overlapping runs must get distinct slots: job %d got GPU %s", j, gpu)
            }
        }
    }

    // Two slots may finish in either order. Launch attempts, not completion
    // times, must follow the shared admission order.
    attempts := make(map[string]*time.Time)
    for _, request := range queueCLI(t, projB, "list").Requests {
        attempts[request.RunID] = request.AttemptedAt
    }
    var previous time.Time
    for _, run := range runs {
        at := attempts[run.ID]
        if at == nil || !at.After(previous) {
            t.Fatalf("run %s was not dispatched in FIFO order: attempted_at=%v previous=%s", run.ID, at, previous)
        }
        previous = *at
    }
    f.shell(`test ! -e "$HOME/canceled-run-started"`)

    // A failed direct preparation can still be fenced and cleaned when the target defaults to queue mode.
    sourceFile(t, projA, "loaf.toml", "[sync]\nmode = 'update'\n")
    if code, out := cli(t, projA, "sync", "--json"); code != 0 {
        t.Fatalf("sync: exit=%d %s", code, out)
    }
    f.shell(`touch "$1/cache/zz-unreadable"; chmod 000 "$1/cache/zz-unreadable"`, runs[0].RemoteDir)
    code, out := cli(t, projA, "run", "--direct", "--json", "--", "/bin/true")
    var prep struct {
        Data execution.View `json:"data"`
    }
    if code != 1 || json.Unmarshal(out, &prep) != nil || prep.Data.ID == "" || prep.Data.Submission != "preparing" {
        t.Fatalf("expected unstarted preparation on copy failure: exit=%d %s", code, out)
    }
    clean(prep.Data.ID)
    f.shell(`chmod 600 "$1/cache/zz-unreadable"; rm "$1/cache/zz-unreadable"`, runs[0].RemoteDir)
}

func TestQueueSupervisorLossReleasesSlot(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    queueCLI(t, project, "enable", "--slots", "1", "--gpus", "0")

    first := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        "printf '%s\\n' \"$$\" > ready; exec /bin/sleep 60")
    second := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        "printf 'finished\\n' > done")
    waitRunFile(t, f, first, "work/ready")
    var record wire.RunRecord
    wait(t, 5*time.Second, func() bool {
        if err := json.Unmarshal([]byte(f.remoteRecord(first.RemoteDir, first.ID)), &record); err != nil {
            t.Fatal(err)
        }
        return record.Status == "running" && record.SupervisorPID > 1 && record.ChildPID > 1
    })
    queued := runCLI(t, project, "status", second.ID, "--json")
    if queued.Status != "queued" {
        t.Fatalf("second job must wait behind the live supervisor: %+v", queued)
    }

    // Fault injection is limited to this fixture. Kill the supervisor first so
    // it cannot record a workload exit, then kill the single exec'd child.
    f.shell("set -eu; test \"$(cat \"$1/runs/$2/work/ready\")\" = \"$4\"; kill -KILL \"$3\" \"$4\"",
        first.RemoteDir, first.ID, strconv.Itoa(record.SupervisorPID), strconv.Itoa(record.ChildPID))
    var lost execution.View
    wait(t, 5*time.Second, func() bool {
        lost = runCLI(t, project, "status", first.ID, "--json")
        return wire.Terminal(lost.Status)
    })
    if lost.Status != "lost" || lost.Reason != "SUPERVISOR_LOST" || lost.CompletedAt == nil || lost.ExitCode != nil {
        t.Fatalf("first run did not converge to terminal supervisor loss: %+v", lost)
    }
    done := runCLI(t, project, "wait", second.ID, "--timeout", "15s", "--json")
    if done.Status != "succeeded" || done.ExitCode == nil || *done.ExitCode != 0 {
        t.Fatalf("next job did not take the freed slot automatically: %+v", done)
    }
    if marker := f.shell("cat \"$1/runs/$2/work/done\"", second.RemoteDir, second.ID); marker != "finished" {
        t.Fatalf("missing next job's completion marker: %q", marker)
    }

    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    cmd := stopCLICommand(ctx, project, "run", "--wait", "--timeout", "20s", "--", "/bin/sh", "-c", "printf 'queued-follow-ok\\n'")
    out, err := cmd.Output() // Human-mode streaming must write the workload log to stdout.
    if err != nil || !strings.Contains("\n"+string(out), "\nqueued-follow-ok\n") {
        t.Fatalf("queued follow did not reach workload stdout: %v\n%s", err, out)
    }
}

func queueCLI(t *testing.T, project string, args ...string) queue.Result {
    t.Helper()
    code, out := cli(t, project, append(append([]string{"queue"}, args...), "--json")...)
    var response struct {
        Data queue.Result `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &response) != nil || response.Data.Status == nil {
        t.Fatalf("queue %v: exit=%d out=%s", args, code, out)
    }
    return response.Data
}
