// Package webhook sends minimal stateless terminal notifications to an HTTP endpoint.
package webhook

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "net"
    "net/http"
    "net/url"
    "strings"
    "time"
)

// Config selects an optional HTTP webhook endpoint and optional bearer env token.
type Config struct {
    URL               string
    BearerToken       string
    AllowInsecureHTTP bool
}

// Payload is the public JSON body posted on a terminal task or idle-shutdown event.
type Payload struct {
    Event       string    `json:"event"`
    RunID       string    `json:"run_id,omitempty"`
    JobKey      string    `json:"job_key,omitempty"`
    Name        string    `json:"name,omitempty"`
    Target      string    `json:"target,omitempty"`
    Status      string    `json:"status,omitempty"`
    ExitCode    *int      `json:"exit_code,omitempty"`
    Reason      string    `json:"reason,omitempty"`
    LogTail     string    `json:"log_tail,omitempty"`
    AutoStopped bool      `json:"auto_stopped,omitempty"`
    OccurredAt  time.Time `json:"occurred_at"`
}

// Validate checks endpoint scheme and safety boundaries without sending network traffic.
func (c Config) Validate() error {
    if c.URL == "" {
        return nil
    }
    u, err := url.Parse(c.URL)
    if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
        return errors.New("invalid webhook URL")
    }
    if u.User != nil {
        return errors.New("webhook URL must not embed credentials")
    }
    if u.Scheme == "http" {
        if c.BearerToken != "" {
            return errors.New("webhook bearer token requires https")
        }
        if !c.AllowInsecureHTTP && !isLoopback(u.Hostname()) {
            return errors.New("non-loopback webhook requires https")
        }
    }
    return nil
}

// Send performs a single bounded JSON POST with redirects disabled.
func Send(ctx context.Context, client *http.Client, cfg Config, payload Payload) error {
    if cfg.URL == "" {
        return nil
    }
    if err := cfg.Validate(); err != nil {
        return err
    }
    if payload.OccurredAt.IsZero() {
        payload.OccurredAt = time.Now().UTC()
    }
    body, err := json.Marshal(payload)
    if err != nil {
        return err
    }
    httpClient := &http.Client{Timeout: 10 * time.Second}
    if client != nil {
        copyClient := *client
        httpClient = &copyClient
        if httpClient.Timeout == 0 || httpClient.Timeout > 30*time.Second {
            httpClient.Timeout = 10 * time.Second
        }
    }
    httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
        return http.ErrUseLastResponse
    }
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
    if err != nil {
        return err
    }
    req.Header.Set("Content-Type", "application/json")
    req.Header.Set("User-Agent", "loaf")
    if cfg.BearerToken != "" {
        req.Header.Set("Authorization", "Bearer "+cfg.BearerToken)
    }
    resp, err := httpClient.Do(req)
    if err != nil {
        return err
    }
    defer resp.Body.Close()
    _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
    if resp.StatusCode < 200 || resp.StatusCode >= 300 {
        return errors.New("webhook rejected: " + resp.Status)
    }
    return nil
}

func isLoopback(host string) bool {
    if strings.EqualFold(host, "localhost") {
        return true
    }
    ip := net.ParseIP(host)
    return ip != nil && ip.IsLoopback()
}
