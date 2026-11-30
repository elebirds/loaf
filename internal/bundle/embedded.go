//go:build loaf_embed

package bundle

import (
    "compress/gzip"
    "embed"
    "encoding/binary"
    "fmt"
)

//go:embed assets/loaf-runner-linux-*.gz
var runners embed.FS

// RunnerGzip returns the packaged gzip stream and the size of its Linux executable.
func RunnerGzip(arch string) ([]byte, int, error) {
    if arch != "amd64" && arch != "arm64" {
        return nil, 0, fmt.Errorf("UNSUPPORTED_ARCH: %s", arch)
    }
    compressed, err := runners.ReadFile("assets/loaf-runner-linux-" + arch + ".gz")
    if err != nil {
        return nil, 0, err
    }
    if len(compressed) < 18 {
        return nil, 0, gzip.ErrHeader
    }
    // The build writes one gzip member per executable, well below 4 GiB,
    // so the trailer's ISIZE gives the exact uncompressed length.
    size := int(binary.LittleEndian.Uint32(compressed[len(compressed)-4:]))
    return compressed, size, nil
}
