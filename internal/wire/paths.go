package wire

import (
    "io/fs"
    "path"
    "strings"
    "unicode/utf8"
)

// ProjectStateDir keeps control files and runs outside the editable checkout.
// Remote paths always use Linux separators, including on Windows clients.
func ProjectStateDir(root string) string {
    return path.Join(path.Dir(root), ".loaf", path.Base(root))
}

func RunDir(root, id string) string { return path.Join(ProjectStateDir(root), "runs", id) }

// ValidOutputPath accepts concrete work-relative subpaths, not the work root.
// Trailing slashes may be removed by callers before validation.
func ValidOutputPath(name string) bool {
    return name != "." && fs.ValidPath(name) && utf8.ValidString(name) && !strings.ContainsAny(name, "\x00\r\n")
}

// ValidSharedDir accepts a single top-level work directory name.
func ValidSharedDir(name string) bool {
    return ValidOutputPath(name) && !strings.ContainsAny(name, "/\\") &&
        name != ".loaf"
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
