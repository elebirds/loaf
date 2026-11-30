package config

import (
    "strconv"
    "strings"

    "github.com/elebirds/loaf/internal/fault"
)

const (
    DefaultMaxSyncFileBytes  int64 = 50 << 20  // 50 MiB
    DefaultMaxSyncTotalBytes int64 = 200 << 20 // 200 MiB
)

// SyncSettings holds optional overrides. Pointers distinguish explicit false/zero from unset.
type SyncSettings struct {
    Mode             string   `toml:"mode,omitempty"`
    RespectGitignore *bool    `toml:"respect_gitignore,omitempty"`
    Checksum         *bool    `toml:"checksum,omitempty"`
    AllowLarge       *bool    `toml:"allow_large,omitempty"`
    MaxFileSize      string   `toml:"max_file_size,omitempty"`
    MaxTotalSize     string   `toml:"max_total_size,omitempty"`
    Exclude          []string `toml:"exclude,omitempty"`
}

// SyncPolicy is the effective strategy, independent of transfer implementation.
type SyncPolicy struct {
    Mode              string   `json:"mode"`
    RespectGitignore  bool     `json:"respect_gitignore"`
    Checksum          bool     `json:"checksum"`
    AllowLarge        bool     `json:"allow_large,omitempty"`
    MaxFileSizeBytes  int64    `json:"max_file_size_bytes"`
    MaxTotalSizeBytes int64    `json:"max_total_size_bytes"`
    Exclude           []string `json:"exclude"`
}

// ParseByteSize parses human-friendly byte sizes like "50MB", "200MiB", "1GB", or raw bytes.
func ParseByteSize(raw string) (int64, error) {
    s := strings.TrimSpace(raw)
    if s == "" {
        return 0, fault.New("BAD_CONFIG", "sync_size", nil)
    }
    upper := strings.ToUpper(s)
    multiplier := int64(1)
    for _, suffix := range []struct {
        unit string
        mult int64
    }{
        {"GIB", 1 << 30},
        {"GB", 1 << 30},
        {"MIB", 1 << 20},
        {"MB", 1 << 20},
        {"KIB", 1 << 10},
        {"KB", 1 << 10},
        {"B", 1},
    } {
        if strings.HasSuffix(upper, suffix.unit) {
            upper = strings.TrimSpace(strings.TrimSuffix(upper, suffix.unit))
            multiplier = suffix.mult
            break
        }
    }
    n, err := strconv.ParseInt(upper, 10, 64)
    if err != nil || n <= 0 {
        return 0, fault.New("BAD_CONFIG", "sync_size", nil)
    }
    if n > (1<<62)/multiplier {
        return 0, fault.New("BAD_CONFIG", "sync_size", nil)
    }
    return n * multiplier, nil
}

// ResolveSync applies global, project, and explicit overrides in that order.
// Scalars override individually; exclusions append (supporting ! negation).
func ResolveSync(layers ...SyncSettings) (SyncPolicy, error) {
    result := SyncPolicy{
        Mode:              "mirror",
        RespectGitignore:  true,
        Checksum:          false,
        MaxFileSizeBytes:  DefaultMaxSyncFileBytes,
        MaxTotalSizeBytes: DefaultMaxSyncTotalBytes,
        Exclude:           []string{},
    }
    for _, layer := range layers {
        if layer.Mode != "" {
            if layer.Mode != "mirror" && layer.Mode != "update" {
                return result, fault.New("BAD_CONFIG", "sync_mode", nil)
            }
            result.Mode = layer.Mode
        }
        if layer.RespectGitignore != nil {
            result.RespectGitignore = *layer.RespectGitignore
        }
        if layer.Checksum != nil {
            result.Checksum = *layer.Checksum
        }
        if layer.AllowLarge != nil {
            result.AllowLarge = *layer.AllowLarge
        }
        if layer.MaxFileSize != "" {
            n, err := ParseByteSize(layer.MaxFileSize)
            if err != nil {
                return result, err
            }
            result.MaxFileSizeBytes = n
        }
        if layer.MaxTotalSize != "" {
            n, err := ParseByteSize(layer.MaxTotalSize)
            if err != nil {
                return result, err
            }
            result.MaxTotalSizeBytes = n
        }
        for _, pattern := range layer.Exclude {
            if pattern == "" || strings.ContainsAny(pattern, "\x00\r\n") || pattern == "!" {
                return result, fault.New("BAD_CONFIG", "sync_exclude", nil)
            }
            result.Exclude = append(result.Exclude, pattern)
        }
    }
    return result, nil
}
