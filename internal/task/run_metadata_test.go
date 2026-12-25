package task

import (
    "strings"
    "testing"
)

func TestRunMetadataRejectsInvalidLabels(t *testing.T) {
    for _, m := range []RunMetadata{{Tags: []string{"bad\nname"}}, {Tags: []string{string([]byte{255})}}, {Tags: []string{""}}, {Tags: []string{strings.Repeat("x", 65)}}, {Tags: make([]string, 17)}} {
        if _, err := NormalizeRunMetadata(m); err == nil {
            t.Fatal(m)
        }
    }
}
