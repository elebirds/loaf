package config

import (
    "regexp"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/webhook"
)

var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// NotifySettings configures an optional user-level stateless terminal HTTP webhook.
type NotifySettings struct {
    Webhook           string `toml:"webhook,omitempty"`
    BearerEnv         string `toml:"bearer_env,omitempty"`
    AllowInsecureHTTP bool   `toml:"allow_insecure_http,omitempty"`
}

// ProjectNotifySettings configures an optional project-level webhook endpoint.
// BearerEnv is intentionally excluded so shared repositories cannot read local env vars.
type ProjectNotifySettings struct {
    Webhook           string `toml:"webhook,omitempty"`
    AllowInsecureHTTP bool   `toml:"allow_insecure_http,omitempty"`
}

// ValidateNotify validates optional webhook settings without reading secret env values.
func ValidateNotify(n NotifySettings) error {
    if n.BearerEnv != "" && !envVarName.MatchString(n.BearerEnv) {
        return fault.Invalid("notify.bearer_env", "invalid_value", "invalid_webhook")
    }
    if n.Webhook == "" {
        return nil
    }
    cfg := webhook.Config{
        URL:               n.Webhook,
        AllowInsecureHTTP: n.AllowInsecureHTTP,
    }
    if n.BearerEnv != "" {
        cfg.BearerToken = "placeholder"
    }
    if err := cfg.Validate(); err != nil {
        return fault.Invalid("notify.webhook", "invalid_value", "invalid_webhook")
    }
    return nil
}
