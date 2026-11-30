package task

import (
    "regexp"

    "github.com/elebirds/loaf/internal/fault"
)

var jobKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// ValidateJobKey accepts a caller label, not a command or a secret.
func ValidateJobKey(key string) error {
    if !jobKeyPattern.MatchString(key) {
        return fault.Invalid("--job-key", "invalid_value", "job_key_invalid")
    }
    return nil
}

func JobKeyExists() error {
    return fault.New("JOB_KEY_EXISTS", "job_key_exists", nil)
}
