package task

import (
    "strings"
    "testing"
)

func TestRunMetadataRejectsInvalidLabels(t *testing.T) {
    for _, m := range [][]string{{"bad\nname"}, {string([]byte{255})}, {""}, {strings.Repeat("x", 65)}, make([]string, 17)} {
        if _, err := NormalizeTags(m); err == nil {
            t.Fatal(m)
        }
    }
}
