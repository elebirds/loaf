package wire

import (
    "io/fs"
    "strings"
    "unicode/utf8"
)

// ValidOutputPath accepts concrete work-relative subpaths, not the work root.
// Trailing slashes may be removed by callers before validation.
func ValidOutputPath(name string) bool {
    return name != "." && fs.ValidPath(name) && utf8.ValidString(name) && !strings.ContainsAny(name, "\x00\r\n")
}

// ValidSharedDir accepts a single top-level work directory name.
func ValidSharedDir(name string) bool {
    return ValidOutputPath(name) && !strings.ContainsRune(name, '/')
}

// SharedDirOverlapsOutputs reports whether an output is the shared mount or
// would be written beneath it. Callers pass validated paths and a top-level dir.
func SharedDirOverlapsOutputs(dir string, outputs []string) bool {
    for _, out := range outputs {
        if out == dir || strings.HasPrefix(out, dir+"/") {
            return true
        }
    }
    return false
}
