package main

import (
    "archive/tar"
    "archive/zip"
    "compress/gzip"
    "io"
    "os"
    "path/filepath"
    "testing"
)

func TestUnixArchiveExecutablePermissionsDoNotDependOnHost(t *testing.T) {
    directory := t.TempDir()
    if err := os.WriteFile(filepath.Join(directory, "loaf"), []byte("built client"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(directory, "README.md"), []byte("manual"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(directory, ".DS_Store"), []byte("junk"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.MkdirAll(filepath.Join(directory, "skills"), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(directory, "skills", ".DS_Store"), []byte("junk"), 0600); err != nil {
        t.Fatal(err)
    }
    output := filepath.Join(t.TempDir(), "package.tar.gz")
    if err := writeTarGZ(output, directory); err != nil {
        t.Fatal(err)
    }
    file, err := os.Open(output)
    if err != nil {
        t.Fatal(err)
    }
    defer file.Close()
    compressed, err := gzip.NewReader(file)
    if err != nil {
        t.Fatal(err)
    }
    defer compressed.Close()
    archive := tar.NewReader(compressed)
    found := map[string]bool{}
    for {
        header, err := archive.Next()
        if err == io.EOF {
            break
        }
        if err != nil {
            t.Fatal(err)
        }
        if filepath.Base(header.Name) == ".DS_Store" {
            t.Fatalf("tar archive must exclude .DS_Store: %s", header.Name)
        }
        mode := int64(0644)
        if header.Name == "loaf" || header.Typeflag == tar.TypeDir {
            mode = 0755
        }
        if header.Mode != mode {
            t.Fatal("target mode depends on host", header.Name, header.Mode)
        }
        if header.Typeflag != tar.TypeDir {
            data, err := io.ReadAll(archive)
            if err != nil || len(data) == 0 {
                t.Fatal(err)
            }
        }
        found[header.Name] = true
    }
    if !found["loaf"] || !found["README.md"] {
        t.Fatal("incomplete archive", found)
    }

    zipOutput := filepath.Join(t.TempDir(), "package.zip")
    if err := writeZIP(zipOutput, directory); err != nil {
        t.Fatal(err)
    }
    zr, err := zip.OpenReader(zipOutput)
    if err != nil {
        t.Fatal(err)
    }
    defer zr.Close()
    for _, f := range zr.File {
        if filepath.Base(f.Name) == ".DS_Store" {
            t.Fatalf("zip archive must exclude .DS_Store: %s", f.Name)
        }
    }
}
