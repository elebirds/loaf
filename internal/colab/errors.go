package colab

import (
    "bytes"
    "encoding/json"
    "net/http"
    "strconv"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

// stripXSSI removes Google's JSON hijacking defense prefix `)]}'\n` if present.
func stripXSSI(data []byte) []byte {
    trimmed := bytes.TrimSpace(data)
    if bytes.HasPrefix(trimmed, []byte(")]}'")) {
        trimmed = trimmed[4:]
        trimmed = bytes.TrimLeft(trimmed, "\r\n")
    }
    return trimmed
}

func parseRetryAfter(hdr http.Header, now time.Time) time.Duration {
    if hdr == nil {
        return 0
    }
    raw := strings.TrimSpace(hdr.Get("Retry-After"))
    if raw == "" {
        return 0
    }
    if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
        return min(time.Duration(secs)*time.Second, colabMaxPollBackoff)
    }
    if when, err := http.ParseTime(raw); err == nil {
        if d := when.Sub(now); d > 0 {
            return min(d, colabMaxPollBackoff)
        }
    }
    return 0
}

// outcomeValue parses Colab's `outcome` field whether serialized as int or string enum.
type outcomeValue struct {
    Int  int
    Text string
    Set  bool
}

func (o *outcomeValue) UnmarshalJSON(data []byte) error {
    trimmed := bytes.TrimSpace(data)
    if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
        return nil
    }
    var n int
    if err := json.Unmarshal(trimmed, &n); err == nil {
        o.Int = n
        o.Set = true
        return nil
    }
    var s string
    if err := json.Unmarshal(trimmed, &s); err == nil {
        o.Text = strings.ToUpper(strings.TrimSpace(s))
        o.Set = true
        return nil
    }
    return nil
}

func (o outcomeValue) isDenylisted() bool {
    return o.Set && (o.Int == 5 || strings.Contains(o.Text, "DENYLIST"))
}

func (o outcomeValue) isQuotaExceeded() bool {
    return o.Set && (o.Int == 2 || o.Text == "QUOTA_EXCEEDED" || strings.Contains(o.Text, "INSUFFICIENT_QUOTA"))
}

func (o outcomeValue) isVariantUnavailable() bool {
    return o.Set && (o.Int == 1 || strings.Contains(o.Text, "QUOTA_DENIED_REQUESTED_VARIANTS"))
}

func (o outcomeValue) isSuccess() bool {
    return o.Set && (o.Int == 4 || o.Text == "SUCCESS")
}

func classifyTunAssignError(status int, hdr http.Header, body []byte, now time.Time) *cloud.APIError {
    retryAfter := parseRetryAfter(hdr, now)
    cleaned := stripXSSI(body)
    var payload struct {
        Outcome outcomeValue `json:"outcome"`
        Error   string       `json:"error"`
        Message string       `json:"message"`
    }
    _ = json.Unmarshal(cleaned, &payload)
    upper := strings.ToUpper(payload.Error + " " + payload.Message + " " + string(cleaned))

    if payload.Outcome.isDenylisted() || strings.Contains(upper, "DENYLIST") || strings.Contains(upper, "ABUSIVE") {
        return &cloud.APIError{Code: "ACCOUNT_RESTRICTED", HTTPStatus: status}
    }
    if status == http.StatusPreconditionFailed || strings.Contains(upper, "TOOMANYASSIGNMENTS") || strings.Contains(upper, "TOO_MANY_ASSIGNMENTS") {
        return &cloud.APIError{Code: "TOO_MANY_INSTANCES", HTTPStatus: status}
    }
    if payload.Outcome.isQuotaExceeded() || strings.Contains(upper, "INSUFFICIENT_QUOTA") || strings.Contains(upper, "QUOTA_EXCEEDED") {
        return &cloud.APIError{Code: "QUOTA_EXCEEDED", HTTPStatus: status}
    }
    if status == http.StatusUnauthorized {
        return &cloud.APIError{Code: "AUTH_REQUIRED", HTTPStatus: status}
    }
    if status == http.StatusForbidden {
        if strings.Contains(upper, "USER_PROJECT_DENIED") {
            return &cloud.APIError{Code: "QUOTA_PROJECT_DENIED", HTTPStatus: status}
        }
        return &cloud.APIError{Code: "PRECONDITION_FAILED", HTTPStatus: status}
    }
    if payload.Outcome.isVariantUnavailable() || status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests {
        return &cloud.APIError{Code: "NO_STOCK", HTTPStatus: status, NoStock: true, Transient: true, RetryAfter: retryAfter}
    }
    if status >= 500 {
        return &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true, Transient: true, RetryAfter: retryAfter}
    }
    if status == http.StatusBadRequest {
        return &cloud.APIError{Code: "PRECONDITION_FAILED", HTTPStatus: status}
    }
    return &cloud.APIError{Code: "BAD_REQUEST", HTTPStatus: status}
}

func classifyHTTPReadError(status int, hdr http.Header, body []byte, now time.Time) *cloud.APIError {
    retryAfter := parseRetryAfter(hdr, now)
    upper := strings.ToUpper(string(stripXSSI(body)))
    switch status {
    case http.StatusUnauthorized:
        return &cloud.APIError{Code: "AUTH_REQUIRED", HTTPStatus: status, BeforeMutation: true}
    case http.StatusForbidden:
        if strings.Contains(upper, "USER_PROJECT_DENIED") || strings.Contains(upper, "SERVICE_DISABLED") {
            return &cloud.APIError{Code: "QUOTA_PROJECT_DENIED", HTTPStatus: status, BeforeMutation: true}
        }
        return &cloud.APIError{Code: "AUTH_FAILED", HTTPStatus: status, BeforeMutation: true}
    case http.StatusNotFound:
        return &cloud.APIError{Code: "INSTANCE_NOT_FOUND", HTTPStatus: status, BeforeMutation: true}
    case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
        return &cloud.APIError{Code: "TRANSIENT_ERROR", HTTPStatus: status, BeforeMutation: true, Transient: true, RetryAfter: retryAfter}
    default:
        return &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true, Transient: status >= 500}
    }
}

type googleRPCError struct {
    Error *struct {
        Code    int    `json:"code"`
        Message string `json:"message"`
        Status  string `json:"status"`
        Details []struct {
            Reason string `json:"reason"`
        }   `json:"details"`
    } `json:"error"`
}

func classifyV1BetaError(status int, hdr http.Header, body []byte, now time.Time, beforeMutation bool) *cloud.APIError {
    retryAfter := parseRetryAfter(hdr, now)
    var ge googleRPCError
    _ = json.Unmarshal(stripXSSI(body), &ge)
    rpcStatus := ""
    reasons := ""
    msg := ""
    if ge.Error != nil {
        rpcStatus = strings.ToUpper(ge.Error.Status)
        msg = strings.ToUpper(ge.Error.Message)
        for _, d := range ge.Error.Details {
            reasons += " " + strings.ToUpper(d.Reason)
        }
    }
    combined := rpcStatus + " " + reasons + " " + msg

    if strings.Contains(combined, "DENYLIST") || strings.Contains(combined, "ABUSIVE") {
        return &cloud.APIError{Code: "ACCOUNT_RESTRICTED", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if strings.Contains(combined, "USER_PROJECT_DENIED") || strings.Contains(combined, "SERVICE_DISABLED") || strings.Contains(combined, "CONSUMER_INVALID") {
        return &cloud.APIError{Code: "QUOTA_PROJECT_DENIED", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if status == http.StatusUnauthorized || rpcStatus == "UNAUTHENTICATED" {
        return &cloud.APIError{Code: "AUTH_REQUIRED", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if status == http.StatusNotFound || rpcStatus == "NOT_FOUND" {
        return &cloud.APIError{Code: "INSTANCE_NOT_FOUND", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if status == http.StatusPreconditionFailed || strings.Contains(combined, "TOO_MANY") {
        return &cloud.APIError{Code: "TOO_MANY_INSTANCES", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if rpcStatus == "FAILED_PRECONDITION" {
        return &cloud.APIError{Code: "PRECONDITION_FAILED", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if rpcStatus == "RESOURCE_EXHAUSTED" || status == http.StatusTooManyRequests {
        if strings.Contains(combined, "QUOTA_EXCEEDED") || strings.Contains(combined, "INSUFFICIENT_QUOTA") || strings.Contains(combined, "COMPUTE_UNITS") {
            return &cloud.APIError{Code: "QUOTA_EXCEEDED", HTTPStatus: status, BeforeMutation: beforeMutation}
        }
        return &cloud.APIError{Code: "NO_STOCK", HTTPStatus: status, NoStock: true, Transient: true, RetryAfter: retryAfter, BeforeMutation: beforeMutation}
    }
    if status == http.StatusServiceUnavailable || rpcStatus == "UNAVAILABLE" {
        return &cloud.APIError{Code: "NO_STOCK", HTTPStatus: status, NoStock: true, Transient: true, RetryAfter: retryAfter, BeforeMutation: beforeMutation}
    }
    if status == http.StatusForbidden || rpcStatus == "PERMISSION_DENIED" {
        return &cloud.APIError{Code: "PRECONDITION_FAILED", HTTPStatus: status, BeforeMutation: beforeMutation}
    }
    if status >= 500 {
        return &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: !beforeMutation, Transient: true, RetryAfter: retryAfter, BeforeMutation: beforeMutation}
    }
    return &cloud.APIError{Code: "BAD_REQUEST", HTTPStatus: status, BeforeMutation: beforeMutation}
}
