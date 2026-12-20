version := "v1.3.0-dev"
module := "github.com/sodinq/territory"
commit := `git rev-parse --short HEAD 2>/dev/null || echo unknown`
build_date := `date -u +%Y-%m-%dT%H:%M:%SZ`
ldflags := "-s -w -X " + module + "/internal/version.Version=" + version + \
	" -X " + module + "/internal/version.GitCommit=" + commit + \
	" -X " + module + "/internal/version.BuildDate=" + build_date

bin := "bin"

default:
    @just --list

build: (server) (agent) (trctl)

server:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/territory-server

agent:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/territory-agent

trctl:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/trctl

test:
    go test -timeout 5m ./... ./api/...

vet:
    go vet ./... ./api/...

fmt-check:
    @files="$(gofmt -l .)"; if [ -n "$files" ]; then echo "gofmt needed on:"; echo "$files"; exit 1; fi

fmt:
    gofmt -w ./cmd ./internal ./api

verify: fmt-check vet test

tools:
    go install github.com/bufbuild/buf/cmd/buf@v1.76.0
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

# Regenerate protobuf code. gen/ is generated, never edited.
proto:
    buf generate

bench:
    go run ./internal/bench/benchcmd

test-etcd:
    sh scripts/test-etcd.sh

dist version="v1.3.0-dev":
    sh scripts/dist.sh {{version}} {{module}} {{commit}} {{build_date}}

extension-packages:
    sh scripts/extension-packages.sh

verify-proto:
    @command -v buf >/dev/null 2>&1 || { echo "skipping: buf is not installed"; exit 0; }
    buf generate
    @test -z "$(git status --porcelain gen)" || { echo "generated proto code is stale: run 'just proto'"; exit 1; }

docs:
    uv run --frozen mkdocs serve

docs-build:
    uv run --frozen mkdocs build --strict

docs-sync:
    uv sync --frozen

# Re-resolve docs dependencies after editing pyproject.toml.
docs-lock:
    uv lock

dev:
    go run ./cmd/territory-server --dev --listen 127.0.0.1:9443

clean:
    rm -rf {{bin}} site .territory
