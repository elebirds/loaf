package task

import (
    "slices"
    "strings"
    "unicode"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/fault"
)

// NormalizeTags bounds printable labels and canonicalizes exact tags.
func NormalizeTags(tags []string) ([]string, error) {
    if len(tags) > 16 {
        return nil, fault.New("BAD_CONFIG", "run_metadata_invalid", nil)
    }
    for _, tag := range tags {
        if tag == "" || !utf8.ValidString(tag) || utf8.RuneCountInString(tag) > 64 || strings.ContainsFunc(tag, unicode.IsControl) {
            return nil, fault.New("BAD_CONFIG", "run_metadata_invalid", nil)
        }
    }
    tags = slices.Clone(tags)
    slices.Sort(tags)
    return slices.Compact(tags), nil
}
