//go:build loaf_embed

package bundle

import (
    "bytes"
    "compress/gzip"
    "embed"
    "encoding/binary"
    "fmt"
    "io"
)

//go:embed assets/loaf-runner-linux-*.gz
var runners embed.FS

// Runner returns the Linux runner for a supported Go architecture.
func Runner(arch string) ([]byte, error) {
    compressed, _, err := RunnerGzip(arch)
    if err != nil {
        return nil, err
    }
    reader, err := gzip.NewReader(bytes.NewReader(compressed))
    if err != nil {
        return nil, err
    }
    defer reader.Close()
    return io.ReadAll(reader)
}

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
