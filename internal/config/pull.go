package config

const ResultsDir = "loaf-results"

// PullPolicy controls the result root and native rsync change detection.
type PullPolicy struct {
    BaseDir  string `json:"base_dir"`
    Checksum bool   `json:"checksum"`
}
