package cli

import (
    "strings"
    "testing"
)

func TestWaitCLIAndOfflineObservations(t *testing.T) {
    o, remote, refs := psFixture(t)
    o.Runs.Observations = o.State
    remote.failID = refs[0].ID
    code, out, stderr := run(t, o, "wait", refs[0].ID, refs[1].ID, "--timeout", "20ms", "--json")
    if code != 1 || stderr != "" || !strings.Contains(out, `"completed":1`) || !strings.Contains(out, `"query_errors":1`) {
        t.Fatal(code, out, stderr)
    }
    o.Runs = nil
    code, out, stderr = run(t, o, "inspect", refs[1].ID, "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"last_observation"`) || !strings.Contains(out, `"status":"unknown"`) {
        t.Fatal(code, out, stderr)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr = run(t, o, "status", "--local", "--lang", lang)
        if code != 0 || stderr != "" || out == "" {
            t.Fatal(code, out, stderr)
        }
    }
}
