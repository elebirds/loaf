package ssh

import (
    "context"
    "encoding/json"
    "fmt"
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/wire"
)

func TestResourceProbePreservesUnitsAndUnknowns(t *testing.T) {
    r := parseResourceObservation([]string{"16", "33554432", "16777216",
        "0, GPU-a, NVIDIA A100, 81920, 1024, 0\n1, GPU-b, NVIDIA A100, 81920, [N/A], [N/A]", "ok:GPU-a\n GPU-a\nGPU-other"})
    if r.CPUCount == nil || *r.CPUCount != 16 || *r.MemoryTotalBytes != 32<<30 || *r.MemoryAvailableBytes != 16<<30 || len(r.GPUs) != 2 {
        t.Fatalf("%+v", r)
    }
    if r.GPUs[0].UtilizationPercent == nil || *r.GPUs[0].UtilizationPercent != 0 || *r.GPUs[0].MemoryUsedBytes != 1<<30 {
        t.Fatalf("%+v", r.GPUs[0])
    }
    if r.GPUs[1].MemoryUsedBytes != nil || r.GPUs[1].UtilizationPercent != nil || r.ObservedAt.IsZero() ||
        r.GPUs[0].ProcessCount == nil || *r.GPUs[0].ProcessCount != 2 || r.GPUs[1].ProcessCount == nil || *r.GPUs[1].ProcessCount != 0 {
        t.Fatalf("%+v", r)
    }
    b, err := json.Marshal(r)
    if err != nil || !strings.Contains(string(b), `"memory_used_bytes":null`) || !strings.Contains(string(b), `"utilization_percent":0`) ||
        !strings.Contains(string(b), `"process_count":0`) {
        t.Fatal(string(b), err)
    }
}

func TestProbeScriptProducesStructuredObservationAndMinimalSkipsOptionalTools(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("executes the Linux environment probe; covered by Linux SSH integration")
    }
    bin := t.TempDir()
    write := func(name, body string) string {
        path := filepath.Join(bin, name)
        if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
            t.Fatal(err)
        }
        return path
    }
    ssh := write("ssh", `if [ "$1" = -V ]; then echo fixture-ssh >&2; exit 0; fi
for arg do command=$arg; done
echo "remote" >> "$LOAF_TEST_PROBE_CALLS"
exec /bin/sh -c "$command"
`)
    write("uname", `case "$1" in -s) echo Linux ;; -m) echo aarch64 ;; esac
`)
    write("rsync", "echo 'rsync fixture'\n")
    write("getconf", "echo 16\n")
    write("df", `test "$2" = "$LOAF_TEST_PROBE_PARENT" || exit 1
printf '%s\n' 'Filesystem 1024-blocks Used Available Capacity Mounted on' 'fixture 104857600 52428800 52428800 50% /'
`)
    calls := filepath.Join(t.TempDir(), "tool-calls")
    requests := filepath.Join(t.TempDir(), "ssh-calls")
    t.Setenv("LOAF_TEST_PROBE_CALLS", requests)
    t.Setenv("LOAF_TEST_TOOL_CALLS", calls)
    home := t.TempDir()
    t.Setenv("HOME", home)
    for _, tool := range []string{"python3", "uv", "nvcc"} {
        write(tool, `printf '%s\n' "${0##*/}" >> "$LOAF_TEST_TOOL_CALLS"`)
    }
    write("nvidia-smi", `printf '%s\n' "$*" >> "$LOAF_TEST_TOOL_CALLS"
case "$1" in
--query-gpu=index,uuid,name,memory.total,memory.used,utilization.gpu) echo '0, GPU-fixture, Fixture GPU, 8192, 1024, 20' ;;
--query-compute-apps=gpu_uuid) echo 'GPU-fixture'; [ "${LOAF_TEST_COMPUTE_FAIL:-no}" != yes ] ;;
*) exit 1 ;;
esac
`)
    t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
    c := &Client{Binary: ssh, RsyncBinary: filepath.Join(bin, "rsync")}
    target := config.Target{Destination: "fixture"}
    parent := t.TempDir()
    root := filepath.Join(parent, "new", "project")
    t.Setenv("LOAF_TEST_PROBE_PARENT", parent)
    report, err := c.Check(context.Background(), target, root, true)
    if err != nil || report.Resources == nil || report.Resources.CPUCount == nil || *report.Resources.CPUCount != 16 || len(report.Resources.GPUs) != 1 {
        t.Fatalf("%+v %v", report, err)
    }
    gpu := report.Resources.GPUs[0]
    if gpu.MemoryTotalBytes == nil || *gpu.MemoryTotalBytes != 8<<30 || gpu.ProcessCount == nil || *gpu.ProcessCount != 1 || report.GPU != "Fixture GPU" {
        t.Fatal(gpu, report.GPU)
    }
    if report.DiskAvailableBytes != 50<<30 || report.DiskTotalBytes != 100<<30 {
        t.Fatalf("incorrect df units or columns: %+v", report)
    }
    if data, err := os.ReadFile(requests); err != nil || string(data) != "remote\n" {
        t.Fatalf("check used more than one SSH request: %q %v", data, err)
    }
    const wantCalls = "python3\nuv\nnvcc\n--query-gpu=index,uuid,name,memory.total,memory.used,utilization.gpu --format=csv,noheader,nounits\n--query-compute-apps=gpu_uuid --format=csv,noheader\n"
    if data, err := os.ReadFile(calls); err != nil || string(data) != wantCalls {
        t.Fatalf("unexpected diagnostic tools: %q %v", data, err)
    }
    t.Setenv("LOAF_TEST_COMPUTE_FAIL", "yes")
    report, err = c.Check(t.Context(), target, root, true)
    if err != nil || report.Resources == nil || len(report.Resources.GPUs) != 1 || report.Resources.GPUs[0].ProcessCount != nil {
        t.Fatalf("failed process query lost GPU data or reported a count: %+v %v", report.Resources, err)
    }
    if err := os.Remove(calls); err != nil {
        t.Fatal(err)
    }
    report, err = c.Preflight(context.Background(), target, root, true)
    if err != nil || report.Resources != nil {
        t.Fatalf("%+v %v", report, err)
    }
    if _, err := os.Stat(calls); !os.IsNotExist(err) {
        t.Fatal("minimal preflight invoked a diagnostic tool", err)
    }
    if report.RunnerPath != "" || report.RunnerVerified {
        t.Fatalf("reported a runner when none existed: %+v", report)
    }
    runner := filepath.Join(home, ".local/share/loaf/bin", wire.Version, "loaf-runner")
    if err := os.MkdirAll(filepath.Dir(runner), 0700); err != nil {
        t.Fatal(err)
    }
    request, err := json.Marshal(runnerVersionRequest(wire.Version))
    if err != nil {
        t.Fatal(err)
    }
    for _, version := range []string{"other", wire.Version} {
        response, err := json.Marshal(wire.Response{FormatVersion: wire.FormatVersion, Version: version, OK: true})
        if err != nil {
            t.Fatal(err)
        }
        script := fmt.Sprintf("#!/bin/sh\nIFS= read -r line\ntest \"$line\" = %s || exit 2\nprintf '%%s' %s\n", Quote(string(request)), Quote(string(response)))
        if err := os.WriteFile(runner, []byte(script), 0700); err != nil {
            t.Fatal(err)
        }
        if err := os.Remove(requests); err != nil {
            t.Fatal(err)
        }
        report, err := c.Preflight(t.Context(), target, root, true)
        if err != nil || report.RunnerPath != runner || report.RunnerVerified != (version == wire.Version) {
            t.Fatalf("preflight with %s runner: %+v %v", version, report, err)
        }
        if data, err := os.ReadFile(requests); err != nil || string(data) != "remote\n" {
            t.Fatalf("runner verification didn't share the preflight SSH call: %q %v", data, err)
        }
    }
}

func TestResourceProbePartialFailureDoesNotInventZero(t *testing.T) {
    for _, fields := range [][]string{{"", "", "", "", ""}, {"-1", "invalid", "0", "private driver error", ""}, {"0", "9223372036854775807", "-1", "0, GPU-a, Model, [N/A], [N/A], NaN", "ok:[N/A]"}} {
        r := parseResourceObservation(fields)
        if r.CPUCount != nil || r.MemoryTotalBytes != nil || len(r.Unavailable) == 0 {
            t.Fatalf("%+v", r)
        }
        if len(r.GPUs) > 0 && (r.GPUs[0].UtilizationPercent != nil || r.GPUs[0].ProcessCount != nil) {
            t.Fatal("invented GPU utilization or process count")
        }
    }
}
