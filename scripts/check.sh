#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
packages=(./cmd/... ./internal/... ./scripts/... ./tests/...)
go run ./scripts/format.go -check
go tool depguard "${packages[@]}"
go test "${packages[@]}"
go vet "${packages[@]}"
go test -race "${packages[@]}"
go tool govulncheck "${packages[@]}"
git diff --check
