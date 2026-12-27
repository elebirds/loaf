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

func TestConcurrentSubmissionsShareProject(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    home, project := stopProject(t, f), t.TempDir()
    queueCLI(t, home, "enable", "--gpus", "0")
    queueCLI(t, home, "pause")
    for n := range 300 {
        sourceFile(t, project, "source-"+strconv.Itoa(n), "same tree")
    }
    ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
    defer cancel()
    var out [3]bytes.Buffer
    var commands []*exec.Cmd
    for i := range out {
        cmd := stopCLICommand(ctx, home, "run", "--target", "lab", "--job-key", "job-"+strconv.Itoa(i), "--json", "--", "true")
        cmd.Dir, cmd.Stdout = project, &out[i]
        if err := cmd.Start(); err != nil {
            t.Fatal(err)
        }
        commands = append(commands, cmd)
    }
    for i, cmd := range commands {
        if err := cmd.Wait(); err != nil {
            t.Errorf("submission %d: %v %s", i, err, out[i].String())
        }
    }
    if r := queueCLI(t, home, "list"); len(r.Requests) != len(commands) {
        t.Fatal(r.Requests)
    }
}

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
printf '%s:%s' "$(cat input.txt)" "$CUDA_VISIBLE_DEVICES" > outputs/result.txt`
    submit := func(project, name string) execution.View {
        t.Helper()
        sourceFile(t, project, "input.txt", name)
        alias, key := "lab", name
        if name == "second" {
            // The same key in another project must reach its own session.
            alias, key = "alias", "first"
        }
        out, err := commandFor(project, "run", "--target", alias, "--priority", "0", "--job-key", key, "--json", "--", "/bin/sh", "-c", program, "_", name).Output()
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
    history, err := commandFor(b, "status", "--json").Output()
    var list struct{ Data execution.History }
    if err != nil || json.Unmarshal(history, &list) != nil || len(list.Data.Runs) != 1 ||
        list.Data.Runs[0].ID != second.ID || list.Data.Runs[0].Submission != "queued" || list.Data.Runs[0].Status != "unknown" {
        t.Fatalf("local history confused queue admission with live state: %v %s", err, history)
    }
    direct := runCLI(t, home, "run", "--direct", "--wait", "--json", "--", "/bin/true")
    if direct.Queue != nil || direct.Status != "succeeded" {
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
    f.shell(`sqlite3 "$1/state.sqlite3" "$2"`, stateDir(failed.RemoteDir),
        "DELETE FROM runs WHERE phase='prepared' AND run_id='"+failed.ID+"'")
    // Update B's source twice while one run is active and the next is waiting.
    third, fourth := submit(b, "third"), submit(b, "fourth")
    if third.RemoteDir != second.RemoteDir || fourth.RemoteDir != second.RemoteDir {
        t.Fatal("expected all three submissions to share the same project cache")
    }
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
    after := runCLI(t, home, "run", "--wait", "--json", "--", "/bin/true")
    if after.Queue != nil || after.Status != "succeeded" {
        t.Fatal(after)
    }

}

func TestQueuePriorityAcrossProjects(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    a, b := stopProject(t, f), stopProject(t, f)
    queueCLI(t, a, "enable", "--gpus", "0")
    running := runCLI(t, a, "run", "--priority", "-5", "--json", "--", "/bin/sh", "-c",
        `echo ready > ready; while [ ! -f "$HOME/release" ]; do sleep .05; done; echo running >> "$HOME/order"`)
    waitRunFile(t, f, running, "work/ready")
    inputs := []struct{ dir, name, priority string }{
        {a, "normal", ""}, {b, "first", "10"}, {b, "low", "-1"}, {a, "second", "10"},
    }
    var runs []execution.View
    for _, in := range inputs {
        args := []string{"run", "--json"}
        if in.priority != "" {
            args = append(args, "--priority", in.priority)
        }
        v := runCLI(t, in.dir, append(args, "--", "/bin/sh", "-c", `echo "$1" >> "$HOME/order"`, "_", in.name)...)
        if v.Queue == nil || v.Queue.State != "queued" {
            t.Fatal(v)
        }
        runs = append(runs, v)
    }
    listed := queueCLI(t, b, "list").Requests
    if len(listed) != 5 || listed[0].RunID != running.ID || listed[0].Priority != -5 {
        t.Fatal("running work was displaced", listed)
    }
    for i, index := range []int{1, 3, 0, 2} {
        r := listed[i+1]
        want := []int{10, 10, 0, -1}[i]
        if r.RunID != runs[index].ID || r.Priority != want || r.Position == nil || *r.Position != i+1 {
            t.Fatal("incorrect queue order", listed)
        }
    }
    low := runCLI(t, b, "status", runs[2].ID, "--json")
    if low.Queue == nil || low.Queue.Priority != -1 || low.Queue.Position == nil || *low.Queue.Position != 4 {
        t.Fatal(low)
    }
    f.shell(`touch "$HOME/release"`)
    if result := runCLI(t, b, "wait", low.ID, "--timeout", "30s", "--json"); result.Status != "succeeded" {
        t.Fatal(result)
    }
    if got := strings.Fields(f.shell(`cat "$HOME/order"`)); !slices.Equal(got, []string{"running", "first", "second", "normal", "low"}) {
        t.Fatal("actual execution order", got)
    }
    wait(t, 5*time.Second, func() bool { return len(queueCLI(t, a, "list").Requests) == 0 })
}

func TestDispatchFailureReleasesSlotAcrossProjects(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    a, b := stopProject(t, f), stopProject(t, f)
    queueCLI(t, a, "enable", "--gpus", "0")
    for _, reason := range []string{"UNSAFE_PATH", "WRITE_FAILED"} {
        sourceFile(t, a, "loaf.toml", "shared_dirs = ['"+reason+"']\n")
        queueCLI(t, a, "pause")
        first := runCLI(t, a, "run", "--json", "--", "true")
        second := runCLI(t, b, "run", "--json", "--", "true")
        // Block either the worktree link or its shared directory before launch.
        if reason == "UNSAFE_PATH" {
            f.shell(`touch "$1/runs/$2/work/$3"`, stateDir(first.RemoteDir), first.ID, reason)
        } else {
            f.shell(`chmod 500 "$1"`, first.RemoteDir)
        }
        queueCLI(t, a, "resume")
        failed := runCLI(t, a, "wait", first.ID, "--timeout", "10s", "--json")
        if reason == "WRITE_FAILED" {
            f.shell(`chmod 700 "$1"`, first.RemoteDir)
        }
        if failed.Status != "failed" || failed.Reason != reason || failed.QueueState() != "completed" || failed.Submission != "queued" {
            t.Fatalf("expected rejected dispatch %s, got %+v", reason, failed)
        }
        if next := runCLI(t, b, "wait", second.ID, "--timeout", "10s", "--json"); next.Status != "succeeded" {
            t.Fatalf("second project did not get the slot: %+v", next)
        }
        if code, out := cli(t, a, "clean", first.ID, "--yes", "--json"); code != 0 {
            t.Fatal(string(out))
        }
        if after := runCLI(t, a, "status", first.ID, "--json"); after.Status != "failed" || after.Reason != reason {
            t.Fatalf("cleanup lost dispatch failure: %+v", after)
        }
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

    updated := queueCLI(t, projB, "enable", "--idle-shutdown", "0s")
    if updated.Status.Slots != 2 || updated.Status.GPUsPerSlot != 1 || !slices.Equal(updated.Status.GPUs, enabled.Status.GPUs) {
        t.Fatalf("timer edit changed another project's capacity: %+v", *updated.Status)
    }
    if code, out := cli(t, projA, "run", "-e", "CUDA_VISIBLE_DEVICES=0", "--json", "--", "true"); code != 2 ||
        !bytes.Contains(out, []byte("CUDA_VISIBLE_DEVICES")) || bytes.Contains(out, []byte("run_id")) {
        t.Fatal(code, string(out))
    }

    // Interleave project admissions. The first two runs hold both slots until
    // the queue and per-run logs have been queried from the other client.
    projects := []string{projA, projB}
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
        runs[i] = runCLI(t, projects[i%2], "run", "--json", "--", "/bin/sh", "-c", program, "_", strconv.Itoa(i), gate)
        if runs[i].Queue == nil || runs[i].Queue.RunID != runs[i].ID {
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
        if request.RunID != run.ID || request.Position == nil || *request.Position != i+1 {
            t.Fatalf("queued request %s: want position=%d, got %+v", run.ID, i+1, request)
        }
    }
    logs := runCLI(t, projA, "logs", runs[2].ID, "--json")
    if logs.Status != "queued" || logs.Reason != "" || logs.QueueState() != "queued" ||
        logs.Queue.Position == nil || *logs.Queue.Position != 1 {
        t.Fatalf("logs did not report the undispatched run and its position: %+v", logs)
    }

    canceledRun := runCLI(t, projA, "run", "--json", "--", "/bin/sh", "-c", `touch "$HOME/canceled-run-started"`)
    canceled := runCLI(t, projA, "stop", canceledRun.ID, "--json")
    if canceledRun.Queue == nil || canceled.Status != "stopped" || canceled.Reason != "QUEUE_CANCELED" {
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
    after := runCLI(t, projA, "wait", canceledRun.ID, "--timeout", "2s", "--json")
    if after.CleanedAt == nil || after.Status != "stopped" || after.Reason != canceled.Reason {
        t.Fatalf("cleanup changed the cancellation outcome: %+v", after)
    }

    attempts := make(map[string]*time.Time)
    f.shell(`touch "$HOME/fifo-release"`)
    for i, project := range projects {
        for j := i; j < len(runs); j += len(projects) {
            view := runCLI(t, project, "wait", runs[j].ID, "--pull", "--timeout", "30s", "--json")
            if view.ID != runs[j].ID || view.Status != "succeeded" || view.ExitCode == nil || *view.ExitCode != 0 ||
                view.Pull == nil || view.Pull.Destination == "" {
                t.Fatalf("%s did not pull its own successful run: %+v", project, view)
            }
            attempts[view.ID] = view.Queue.AttemptedAt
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
    if code, out := cli(t, projA, "push", "--json"); code != 0 {
        t.Fatalf("sync: exit=%d %s", code, out)
    }
    f.shell(`chmod 500 "$1/runs"`, stateDir(runs[0].RemoteDir))
    code, out := cli(t, projA, "run", "--direct", "--json", "--", "/bin/true")
    f.shell(`chmod 700 "$1/runs"`, stateDir(runs[0].RemoteDir))
    var prep struct {
        Data execution.View `json:"data"`
    }
    if code != 1 || json.Unmarshal(out, &prep) != nil || prep.Data.ID == "" || prep.Data.Submission != "not_submitted" {
        t.Fatalf("expected unstarted preparation on copy failure: exit=%d %s", code, out)
    }
    clean(prep.Data.ID)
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
        stateDir(first.RemoteDir), first.ID, strconv.Itoa(record.SupervisorPID), strconv.Itoa(record.ChildPID))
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
    if marker := f.shell("cat \"$1/runs/$2/work/done\"", stateDir(second.RemoteDir), second.ID); marker != "finished" {
        t.Fatalf("missing next job's completion marker: %q", marker)
    }

    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    cmd := stopCLICommand(ctx, project, "run", "--wait", "--", "/bin/sh", "-c", "printf 'queued-follow-ok\\n'")
    out, err := cmd.Output()
    if err != nil || !strings.Contains(string(out), "r_") || strings.Contains(string(out), "queued-follow-ok") {
        t.Fatalf("queued wait must report the run without streaming its log: %v\n%s", err, out)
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

// A training agent can disconnect after submission. A separate evaluation
// checkout needs only its IDs and the same local state, even after an alias change.
func TestQueuedCheckpointReuseAcrossProjects(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    home, train, eval := stopProject(t, f), t.TempDir(), t.TempDir()
    ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
    defer cancel()
    invoke := func(dir string, args ...string) string {
        t.Helper()
        cmd := stopCLICommand(ctx, home, args...)
        cmd.Dir = dir
        out, err := cmd.Output()
        if err != nil {
            if exit, ok := err.(*exec.ExitError); ok {
                t.Fatalf("%v: %v %s %s", args, err, out, exit.Stderr)
            }
            t.Fatal(err)
        }
        return string(out)
    }
    queueCLI(t, home, "enable", "--slots", "1", "--gpus", "0")
    queueCLI(t, home, "pause")
    const model = "outputs/best model.pt"
    ids := map[string]string{}
    for _, key := range []string{"a", "b"} {
        sourceFile(t, train, "seed", strings.ToUpper(key))
        sourceFile(t, train, "train.sh", `set -eu
mkdir -p outputs
echo train >> "$HOME/starts"
printf 'weights-%s' "`+key+`$(cat seed)" > 'outputs/best model.pt'
printf 'metrics-%s' "$(cat seed)" > outputs/metrics`)
        out := invoke(train, "run", "-q", "--target", "lab", "--job-key", key, "--", "sh", "train.sh")
        id := strings.TrimSuffix(out, "\n")
        if len(id) != 26 || !strings.HasPrefix(id, "r_") || out != id+"\n" {
            t.Fatalf("unexpected receipt %q", out)
        }
        ids[key] = id
    }
    if ids["a"] == ids["b"] || queueCLI(t, home, "list").Status.Queued != 2 {
        t.Fatal(ids)
    }
    if code, out := cli(t, home, "path", ids["a"], "train.sh", "--json"); code != 1 || !bytes.Contains(out, []byte("OUTPUT_UNCONFIRMED")) {
        t.Fatal(code, string(out))
    }
    rejected := func(want string) {
        t.Helper()
        out, err := stopCLICommand(ctx, home, "exec", "--workdir-of", ids["a"], "--json", "--", "touch", "wrong-place").Output()
        if err == nil || !bytes.Contains(out, []byte(`"code":"`+want+`"`)) {
            t.Fatal(err, string(out))
        }
    }
    rejected("OUTPUT_UNCONFIRMED")
    queueCLI(t, home, "resume")
    if code, out := cli(t, home, "machine", "add", "lab", "--replace", "--ssh", "ssh -p 9 nobody@127.0.0.1", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    sourceFile(t, eval, "loaf.toml", "[outputs]\npaths=['scores']\n")
    sourceFile(t, eval, "eval.sh", `set -eu
test "$CUDA_VISIBLE_DEVICES" = 0
echo eval >> "$HOME/starts"
mkdir scores
sed 's/^weights-/score-/' "$1" > scores/result`)
    for _, key := range []string{"a", "b"} {
        id := ids[key]
        finished := runCLI(t, home, "wait", id, "--timeout", "20s", "--json")
        if finished.Status != "succeeded" || finished.WorkDir != stateDir(finished.RemoteDir)+"/runs/"+id+"/work" {
            t.Fatal(finished)
        }
        if got := invoke(eval, "exec", "--workdir-of", id, "--", "cat", "seed"); got != strings.ToUpper(key) {
            t.Fatal(got)
        }
        metrics := pullCLI(t, home, 0, id, "--path", "outputs/metrics", "--json")
        want := key + strings.ToUpper(key)
        if b, err := os.ReadFile(filepath.Join(metrics.Destination, "outputs", "metrics")); err != nil || string(b) != "metrics-"+strings.ToUpper(key) {
            t.Fatal(string(b), err)
        }
        file := invoke(eval, "path", id, model)
        if file != finished.WorkDir+"/"+model+"\n" {
            t.Fatal(file)
        }
        out := invoke(eval, "run", "--on-run", id, "--job-key", key, "--priority", "0", "--pull", "--json", "--", "sh", "eval.sh", strings.TrimSuffix(file, "\n"))
        var result struct{ Data execution.View }
        if json.Unmarshal([]byte(out), &result) != nil || result.Data.Status != "succeeded" || result.Data.Pull == nil || result.Data.ID == id || result.Data.RemoteDir == finished.RemoteDir {
            t.Fatal(out)
        }
        if b, err := os.ReadFile(filepath.Join(result.Data.Pull.Destination, "scores", "result")); err != nil || string(b) != "score-"+want {
            t.Fatal(string(b), err)
        }
        if _, err := os.Stat(filepath.Join(metrics.Destination, model)); !os.IsNotExist(err) {
            t.Fatal("downloaded weights", err)
        }
    }
    f.shell(`test "$(grep -c train "$HOME/starts")" -eq 2 && test "$(grep -c eval "$HOME/starts")" -eq 2`)
    if code, out := cli(t, home, "clean", ids["a"], "--yes", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    if code, out := cli(t, home, "path", ids["a"], model, "--json"); code != 1 || !bytes.Contains(out, []byte("RUN_CLEANED")) {
        t.Fatal(code, string(out))
    }
    if code, out := cli(t, home, "run", "--on-run", ids["a"], "--json", "--", "true"); code != 1 || !bytes.Contains(out, []byte("RUN_CLEANED")) {
        t.Fatal(code, string(out))
    }
    rejected("RUN_CLEANED")
    if got := invoke(eval, "path", ids["b"], model); !strings.Contains(got, ids["b"]) {
        t.Fatal(got)
    }
}
