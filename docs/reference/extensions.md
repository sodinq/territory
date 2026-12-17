# Extensions

An extension is a directory with an `extension.hcl` manifest and the files it
names. The control plane stores uploaded packages; the agent runs `agent`
platform packages installed on the node and exposes their runtimes under the
manifest id.

## Package layout

```
<extensions_dir>/<id>/<version>/
|-- extension.hcl
|-- <entrypoint>          executable, named by manifest.entrypoint
`-- <other files>         flat: no subdirectories
```

- Version directories are kept after an upgrade; installing an older version
  again rolls back to what is on disk.
- Uploads are `multipart/form-data` via `trctl extension install`, capped at
  64 MiB; the entrypoint is marked executable and its SHA-256 is recorded on
  the `Extension` object.

## `extension.hcl`

```hcl
extension "minecraft.paper" {
  version      = "0.1.0"
  platform     = "agent"
  entrypoint   = "paper-extension"
  host_api     = "v1"
  capabilities = ["runtime.minecraft.paper"]
  requires     = ["filesystem.workload-dirs", "filesystem.artifact-cache"]
}
```

| Field | Meaning |
| --- | --- |
| label | Extension id: DNS-1123 name, also the runtime id for runtime extensions. |
| `version` | Letters, digits, dots, `+`, `-`; must match the version directory. |
| `platform` | `agent` (default) or `control-plane`. |
| `entrypoint` | File name inside the package; no path separators. |
| `host_api` | `v1` or empty. |
| `capabilities` | What the binary provides: `runtime.<name>` or `controller.<name>`. |
| `requires` | Grants it needs, drawn from the catalogue below. |
| `resource` blocks | Kinds the extension registers (`group`, `version`, `kind`, `plural`, optional `scope`). |

### Capability grant catalogue

| Grant | Means |
| --- | --- |
| `filesystem.workload-dirs` | Read and write the `WorkDir` of the allocations handed to it. Required for any runtime extension (`Prepare`/`Stop`/`Cleanup` refuse without it). |
| `filesystem.artifact-cache` | See the node-wide `ArtifactDir` and `RuntimeDir`. Without it those fields are sent empty. |
| `resources.read` | Read resources through a controller extension's service (T15). |
| `resources.write` | Write resources through that service (T15). |
| `resources.watch` | Watch resources through that service (T15). |

A `requires` entry outside the catalogue makes the manifest invalid. A binary
that reports a capability the manifest does not declare for it is refused at
handshake, and so is a binary that omits one the manifest declares.

## Runtime extensions

An `agent` extension whose id is a runtime id (for example `minecraft.paper`).
The agent registers each one under the manifest id (superseding a compiled-in
runtime with the same name) and starts its process under `internal/host`.

Packages reach the node two ways:

| Source | Behaviour |
| --- | --- |
| Control plane (`trctl extension install`) | The agent lists `Extension` objects every 15 s, filters `platform = Agent`, downloads each package (`GET .../extensions/{name}/package`), installs it under `<data-dir>/extensions/<id>/<version>/` and starts it. An upgrade stops the old process, installs the new version (old directories stay) and starts the new one. Removing the `Extension` object stops the process, unregisters the runtime and deletes the package directory. |
| Node disk | Packages already under `<data-dir>/extensions/<id>/<version>/` are started for ids the control plane does not list; the highest version per id wins. A control-plane entry for the same id takes over from a local package. |

| Flag | Default | Meaning |
| --- | --- | --- |
| `territory-agent --extensions-dir` | `<data-dir>/extensions` | Where packages live on the node. |
| `territory-agent --api-server` | derived from `--control-plane` (same host, port 9443, scheme follows `--insecure`) | Control-plane HTTP API used for listing and downloading packages; `TERRITORY_SERVER` sets it too. |
| `territory-agent` config `ExtensionSyncInterval` | 15 s | How often the node re-checks the control plane. |

#### Shipped runtimes

`cmd/territory-runtime` is the runtime extension binary: it serves
`minecraft.paper` or `minecraft.vanilla` (chosen by the extension id the host
passes) over the socket, using `internal/runtimehost`.

```console
$ just extension-packages
packaged minecraft.paper 0.1.0 -> dist/extensions/minecraft.paper/0.1.0
packaged minecraft.vanilla 0.1.0 -> dist/extensions/minecraft.vanilla/0.1.0
$ trctl extension install minecraft.vanilla --source dist/extensions/minecraft.vanilla/0.1.0
```

| Runtime | Server jar | Notes |
| --- | --- | --- |
| `minecraft.paper` | PaperMC Fill v3 API, newest `STABLE` build, SHA-256 verified, cached in the artifact directory | The same implementation the agent compiles in; installing the extension moves it out of process. |
| `minecraft.vanilla` | Mojang's version manifest v2, server jar checked against the published SHA-1, cached at `<artifact_dir>/vanilla/<version>/server.jar` | A jar already in that path is trusted and used without a network call. |

Both runtimes write `eula.txt`, `server.properties` and `logs/` through the
shared `internal/agent/runtime/minecraft` helpers and launch `java ... -jar
<absolute jar> nogui`. When no extension provides `minecraft.paper`, the
agent's compiled-in runtime is still used as the fallback.

## Control-plane extensions

A package with `platform = "control-plane"` is started by the control plane
itself from its extensions store (`<extensions_dir>/<id>/<version>/`, sockets
in `<extensions_dir>/.run/`). The control plane's extension supervisor lists
and watches `Extension` objects:

| Situation | Behaviour |
| --- | --- |
| Installed or upgraded | The process starts from the version directory named by `spec.version`; `status.phase` becomes `Running` (condition `Ready`/`Running`, `observedGeneration` = the object's generation, message `pid N`). An upgrade stops the old process first. |
| Process exits or handshake fails | The host restarts it with backoff and `status` becomes `Degraded` with the reason in `conditions` (`HandshakeFailed`, `Exited`, ...). |
| Package missing on disk or `spec.manifest` invalid | `status` becomes `Degraded`, condition `Ready=False`, reason `StartFailed` or `Invalid`, message naming the cause. |
| Deleted or `platform` changed | The process is stopped and the status is left to the new owner. |

## Process contract

The host launches `<packageDir>/<entrypoint>` in its own process group with an
environment built from scratch:

| Variable | Value |
| --- | --- |
| `PATH` | the host's `PATH` |
| `TERRITORY_EXTENSION_ID`, `_VERSION` | manifest id and version |
| `TERRITORY_EXTENSION_DIR` | the version directory (absolute) |
| `TERRITORY_EXTENSION_SOCKET` | Unix socket path the extension must serve |
| `TERRITORY_EXTENSION_CAPABILITIES` | comma-separated `requires` grants |

Nothing else from the host environment is inherited. The extension serves
`territory.runtime.v1.RuntimeService` on that socket:

| RPC | Contract |
| --- | --- |
| `Describe` | Returns `name` (must equal the manifest id), `version`, `capabilities` (exact set of the manifest's `capabilities`) and `host_api_version` (`v1`). Called before anything else; a mismatch stops the process. |
| `Prepare` | Receives the allocation JSON, `work_dir`, and — only with `filesystem.artifact-cache` — `artifact_dir` and `runtime_dir`. Returns the command, working dir, env, `ready_address`, timeouts and artifacts. `dir` defaults to `work_dir`; `dir` and every artifact path must be absolute and inside a granted directory. |
| `Stop`, `Cleanup` | Receive the allocation JSON and `work_dir`; return when the runtime has done its part. |

A process that exits or fails its handshake is reported `Degraded` with a
reason and restarted with exponential backoff (500 ms base, 15 s cap, reset
after a minute of uptime). Cancelling the host stops the process (SIGTERM to
the group, then SIGKILL after the stop timeout) and removes the socket.

## Limitations in 0.2

- Extensions run as the agent's user, in their own process group but without a
  separate user or filesystem sandbox.
- Subdirectories inside a package are refused.
- Agent-platform extensions: host process state (`Running`/`Degraded`) is
  logged on the node and not written back to `Extension.status`; only
  control-plane extensions get process state written back.
