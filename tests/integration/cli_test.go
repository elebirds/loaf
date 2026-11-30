package integration

import (
    "context"
    "io"
    "os"
    "strings"
    "testing"
    "time"
)

func TestPackagedTerminalQueriesStayFinite(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for packaged PTY entry checks")
    }
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    for _, tc := range []struct {
        name string
        args []string
    }{
        {"help", []string{"-i"}},
        {"cloud help", []string{"cloud", "-i"}},
        {"machine list", []string{"machine", "list", "-i"}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
            defer cancel()
            cmd := stopCLICommand(ctx, t.TempDir(), tc.args...)
            cmd.Env = append(cmd.Env, "TERM=xterm-256color", "NO_COLOR=1")
            terminal, wait := startTerminal(t, cmd)
            defer terminal.Close()
            output := make(chan []byte, 1)
            go func() { data, _ := io.ReadAll(terminal); output <- data }()
            done := make(chan error, 1)
            go func() { done <- wait() }()
            select {
            case err := <-done:
                if err != nil {
                    t.Fatal(err)
                }
            case <-ctx.Done():
                t.Fatalf("%v waited for terminal input: %v", tc.args, ctx.Err())
            }
            select {
            case data := <-output:
                if strings.TrimSpace(string(data)) == "" || strings.Contains(string(data), "\x1b]11;?") {
                    t.Fatalf("unexpected terminal output for %v: %q", tc.args, data)
                }
            case <-ctx.Done():
                t.Fatal("packaged call did not close its output")
            }
        })
    }
}
