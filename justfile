version := "v1.1.0-dev"
module := "github.com/sodinq/territory"
commit := `git rev-parse --short HEAD 2>/dev/null || echo unknown`
build_date := `date -u +%Y-%m-%dT%H:%M:%SZ`
ldflags := "-s -w -X " + module + "/internal/version.Version=" + version + \
	" -X " + module + "/internal/version.GitCommit=" + commit + \
	" -X " + module + "/internal/version.BuildDate=" + build_date

bin := "bin"

default:
    @just --list

# Build every binary into ./bin.
build: (server) (agent) (trctl)

# Build the control plane.
server:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/territory-server

# Build the node agent.
agent:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/territory-agent

# Build the CLI.
trctl:
    @mkdir -p {{bin}}
    go build -trimpath -ldflags '{{ldflags}}' -o {{bin}}/ ./cmd/trctl

# Unit tests: no etcd, no network, no JVM.
test:
    go test -timeout 5m ./... ./api/...

# Static checks.
vet:
    go vet ./... ./api/...

# Fail when any file is not gofmt'd.
fmt-check:
    @files="$(gofmt -l .)"; if [ -n "$files" ]; then echo "gofmt needed on:"; echo "$files"; exit 1; fi

# Format the tree in place.
fmt:
    gofmt -w ./cmd ./internal ./api

# Everything CI runs.
verify: fmt-check vet test

# Install the proto toolchain into GOBIN (buf, protoc-gen-go, protoc-gen-go-grpc).
# Versions match the headers in gen/ so regenerating produces no diff.
tools:
    go install github.com/bufbuild/buf/cmd/buf@v1.76.0
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

# Regenerate protobuf code. gen/ is generated, never edited.
proto:
    buf generate

# Run the benchmark suite, write the figures to docs/explanation/performance.md
# and fail when an envelope check misses its threshold by more than tolerance.
bench:
    go run ./internal/bench/benchcmd

# Run the etcd integration tests against a throwaway etcd container.
test-etcd:
    sh scripts/test-etcd.sh

# Build release archives and checksums into ./dist.
dist version="v1.1.0-dev":
    sh scripts/dist.sh {{version}} {{module}} {{commit}} {{build_date}}

# Build the runtime extension packages into ./dist/extensions/<id>/<version>/.
extension-packages:
    sh scripts/extension-packages.sh

# Fail when generated proto code is stale.
verify-proto:
    @command -v buf >/dev/null 2>&1 || { echo "skipping: buf is not installed"; exit 0; }
    buf generate
    @test -z "$(git status --porcelain gen)" || { echo "generated proto code is stale: run 'just proto'"; exit 1; }

# Serve the documentation site on http://127.0.0.1:8000.
docs:
    uv run --frozen mkdocs serve

# Build the documentation site into ./site, failing on broken links.
docs-build:
    uv run --frozen mkdocs build --strict

# Refresh the docs virtualenv from uv.lock.
docs-sync:
    uv sync --frozen

# Re-resolve docs dependencies after editing pyproject.toml.
docs-lock:
    uv lock

# Run a self-contained cluster on loopback (state is in memory).
dev:
    go run ./cmd/territory-server --dev --listen 127.0.0.1:9443

# Remove build output and dev cluster state.
clean:
    rm -rf {{bin}} site .territory
