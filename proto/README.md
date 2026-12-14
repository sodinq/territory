# proto/

The wire contracts of territory. Protobuf definitions live here; generated
Go code is **not** checked in yet, because nothing compiled depends on it.

```
proto/
└── territory/
    ├── agent/v1/agent.proto      control plane <-> node agent session
    └── runtime/v1/runtime.proto  agent <-> out-of-process runtime extension
```

## Status

| Contract | Defined | Wired up |
| --- | --- | --- |
| `agent.v1.AgentService` | yes | no — task **T10** |
| `runtime.v1.RuntimeService` | yes | no — task **T11** (0.2 for the process boundary) |

Until T10, the agent and control plane speak JSON over HTTP
(`internal/apiserver`), and runtimes are compiled into the agent behind the
`internal/agent/runtime.Runtime` interface. The proto files are the
agreement those implementations are written against, so the transport swap
does not change any business logic.

## Generating

Generation is deliberately not part of `go build`: a checkout builds with
only the Go toolchain. To regenerate after editing a `.proto`:

```bash
# with buf (preferred)
go install github.com/bufbuild/buf/cmd/buf@latest
buf generate

# or with protoc
protoc --go_out=gen/go --go_opt=paths=source_relative \
       --go-grpc_out=gen/go --go-grpc_opt=paths=source_relative \
       -I proto proto/territory/agent/v1/agent.proto \
       -I proto proto/territory/runtime/v1/runtime.proto
```

Generated packages land under `gen/go/territory/...` with the import path
`github.com/sodinq/territory/gen/go/territory/...` (see each file's
`go_package` option).

## Rules

- Message fields are only ever added, never renumbered or removed: an agent
  and a control plane of adjacent versions must interoperate during a
  rolling upgrade.
- Desired state is sent as a **full object**, never a patch. Reconciling
  from full state is what makes reconnects idempotent.
- No credentials travel in messages. Identity is the mTLS client
  certificate; authorisation is decided by the control plane before it
  sends anything.
