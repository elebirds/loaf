package webhook

import (
    "context"
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "testing"
)

func TestValidateAndSend(t *testing.T) {
    if err := (Config{URL: "http://example.com/hook"}).Validate(); err == nil {
        t.Fatal("expected non-loopback http rejection")
    }
    if err := (Config{URL: "http://127.0.0.1:8080/hook", BearerToken: "secret"}).Validate(); err == nil {
        t.Fatal("expected http bearer rejection")
    }
    if err := (Config{URL: "https://example.com/hook", BearerToken: "secret"}).Validate(); err != nil {
        t.Fatal(err)
    }
    var got Payload
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.Method != http.MethodPost {
            t.Fatalf("method = %s", r.Method)
        }
        if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
            t.Fatal(err)
        }
        w.WriteHeader(http.StatusAccepted)
    }))
    defer server.Close()
    code := 0
    err := Send(context.Background(), server.Client(), Config{URL: server.URL}, Payload{
        Event:    "run.finished",
        RunID:    "r_0123456789abcdef01234567",
        Status:   "succeeded",
        ExitCode: &code,
    })
    if err != nil {
        t.Fatal(err)
    }
    if got.Event != "run.finished" || got.Status != "succeeded" || got.ExitCode == nil || *got.ExitCode != 0 || got.OccurredAt.IsZero() {
        t.Fatalf("unexpected payload: %+v", got)
    }
}
