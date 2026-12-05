# tvcast, run `just` to list the recipes

version := `sed -n 's/^const Version = "\(.*\)"/\1/p' internal/version/version.go`

default:
    @just --list

# gofmt, vet, the script's syntax (when node is there), tests, and the builds for every release platform
check:
    test -z "$(gofmt -l .)" || { gofmt -l .; exit 1; }
    go vet ./...
    if command -v node >/dev/null; then node --check internal/web/static/remote.js; fi
    go test ./...
    for p in amd64 arm64; do CGO_ENABLED=0 GOOS=linux GOARCH=$p go build -o /dev/null ./cmd/tvcast; done
    CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o /dev/null ./cmd/tvcast

# Run it here: just run [-config path] [-debug]
run *args:
    go run ./cmd/tvcast {{args}}

# Static binary for this machine, in dist/
build:
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/tvcast ./cmd/tvcast

# The version in the source
version:
    @echo {{version}}

# The release binaries in dist/, for `gh release create v{{version}} dist/*`
release: check
    #!/usr/bin/env bash
    set -euo pipefail
    rm -rf dist && mkdir dist
    for p in amd64 arm64 arm; do
        name=tvcast-{{version}}-linux-$p
        [ $p = arm ] && name=tvcast-{{version}}-linux-armv7
        CGO_ENABLED=0 GOOS=linux GOARCH=$p GOARM=7 go build -trimpath -ldflags="-s -w" -o dist/$name ./cmd/tvcast
    done
    (cd dist && sha256sum tvcast-* > SHA256SUMS)
    ls -l dist
