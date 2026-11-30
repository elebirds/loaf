package integration

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strconv"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

func TestV1MultiAgentFIFOQueuePositionGPUSlotsAndWaitPull(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    projA, projB := stopProject(t, f), stopProject(t, f)
    enabled := closeoutQueue(t, projA, "enable", "--slots", "2", "--gpus", "0,1")
    if enabled.Status.Slots != 2 || enabled.Status.GPUsPerSlot != 1 {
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
    while [ ! -f "$HOME/v1-fifo-release" ]; do sleep .05; done
fi
mkdir -p outputs
printf '%s:%s\n' "$1" "$CUDA_VISIBLE_DEVICES" > outputs/result.txt`
    for i := range runs {
        gate := "open"
        if i < 2 {
            gate = "gated"
        }
        runs[i] = runCLI(t, projects[i%2], "run", "--queue", "--tag", tags[i%2], "--json", "--", "/bin/sh", "-c",
            program, "_", strconv.Itoa(i), gate)
        if runs[i].QueueRequestID == "" {
            t.Fatalf("job %d lacks queue identity: %+v", i, runs[i])
        }
    }
    waitRunFile(t, f, runs[0], "work/ready")
    waitRunFile(t, f, runs[1], "work/ready")
    if runs[0].RemoteDir == runs[1].RemoteDir {
        t.Fatalf("the projects share a remote work root: %s", runs[0].RemoteDir)
    }

    listed := closeoutQueue(t, projB, "list")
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

    f.shell(`touch "$HOME/v1-fifo-release"`)
    for i, project := range projects {
        code, out := cli(t, project, "wait", "--tag", tags[i], "--pull", "--timeout", "30s", "--json")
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
    for _, request := range closeoutQueue(t, projB, "list").Requests {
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
}

func TestV1SupervisorKillReleasesQueueSlotAndDispatchesNext(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    closeoutQueue(t, project, "enable", "--slots", "1", "--gpus", "0")

    first := runCLI(t, project, "run", "--queue", "--json", "--", "/bin/sh", "-c",
        "printf '%s\\n' \"$$\" > ready; exec /bin/sleep 60")
    second := runCLI(t, project, "run", "--queue", "--json", "--", "/bin/sh", "-c",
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
    done := runCLI(t, project, "status", second.ID, "--wait", "15s", "--json")
    if done.Status != "succeeded" || done.ExitCode == nil || *done.ExitCode != 0 {
        t.Fatalf("next job did not take the freed slot automatically: %+v", done)
    }
    if marker := f.shell("cat \"$1/runs/$2/work/done\"", second.RemoteDir, second.ID); marker != "finished" {
        t.Fatalf("missing next job's completion marker: %q", marker)
    }
}

func TestV1MaxRuntimeSetupArgvIsolationAndQueuedFollow(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)

    limited := runCLI(t, project, "run", "--max-runtime", "1s", "--wait", "20s", "--json", "--", "/bin/sleep", "30")
    if limited.Status != "stopped" || limited.Reason != "MAX_RUNTIME_EXCEEDED" || limited.CompletedAt == nil {
        t.Fatalf("Supervisor did not stop the workload at its runtime cap: %+v", limited)
    }

    sourceFile(t, project, "loaf.toml", "[run]\nsetup = \". ./check_args.sh\"\n")
    sourceFile(t, project, "check_args.sh", "if [ \"$#\" -ne 0 ]; then exit 23; fi\nprintf 'setup-zero-args\\n'\n")
    setup := runCLI(t, project, "run", "--wait", "20s", "--json", "--", "/bin/sh", "-c",
        "printf \"ARGS=%s:%s\\n\" \"$1\" \"$2\"", "_", "foo", "bar")
    if setup.Status != "succeeded" || setup.Log == nil || setup.Log.Text != "setup-zero-args\nARGS=foo:bar\n" {
        t.Fatalf("setup ran with leaked argv, or workload argv changed: %+v", setup)
    }

    closeoutQueue(t, project, "enable", "--slots", "1", "--gpus", "0")
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    cmd := stopCLICommand(ctx, project, "run", "--queue", "--wait", "20s", "--", "/bin/sh", "-c", "printf 'queued-follow-ok\\n'")
    out, err := cmd.Output() // Human-mode streaming must write the workload log to stdout.
    if err != nil || !strings.Contains("\n"+string(out), "\nqueued-follow-ok\n") {
        t.Fatalf("queued follow did not reach workload stdout: %v\n%s", err, out)
    }
}

func closeoutQueue(t *testing.T, project string, args ...string) queue.Result {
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
