# Roadmap

Each release has one demo that must work end to end. Anything that does not
serve that demo waits.

## 0.1 — Foundation

**Demo:** on one machine, run a dev cluster, apply a workload, see a Paper
server running `1/1`, kill it and watch it restart.

- Resource model, etcd storage with the spec/status split.
- API server: CRUD, watch, discovery, health, metrics.
- Scheduler: filters, scores, placement.
- Controllers: node lifecycle, replica allocation.
- Agent: registration, allocation watch, heartbeat, supervisor, Paper runtime.
- Cluster CA, client certificates, join tokens.
- `trctl init/join/token/apply/get/describe/logs`.

Current state: shipped as v0.1.0 - `trctl init`, `trctl join`, a workload, a
real Paper server started and restarted by the agent, log streaming, events
and release archives. The [tutorial](../tutorial.md) covers the dev path.

## 0.1.x — Hardening

No new features; what usage demands.

- etcd integration tests, watch resume after compaction.
- Agent restart adopts its running processes instead of reporting them failed.
- `trctl apply` for JSON objects with server-side dry-run.
- API rate limits and request budgets.

## 0.2 - Extensions

**Demo:** install a runtime and a controller extension from the CLI; the
runtime runs Minecraft servers out of process, the controller registers a new
kind with JSON Schema validation and reconciles it into a Workload.

- Runtimes as out-of-process extensions behind the existing gRPC contract.
- Dynamic resource kinds: extensions register kinds, the API serves them with
  JSON Schema validation.
- Extension host: install, upgrade, rollback, capability grants.
- A second runtime, proving the contract is real.

Current state: shipped as v0.2.0 - `ResourceDefinition` kinds with JSON Schema
validation, `trctl extension install|upgrade|uninstall`, the extension host on
both control plane and agent (runtime and controller extensions, capability
grants, status writeback), `minecraft.vanilla` as the second runtime, and the
ProxyGroup example controller. What waits for 0.3 or hardening: controller read
and watch RPCs, per-extension users or sandboxes, multi-control-plane
coordination, and per-kind RBAC. The reference is
[Extensions](../reference/extensions.md); the task guide is
[Authoring extensions](../authoring-extensions.md).

## 0.3 — Operations

- High-availability control plane: multiple API servers, leader election, etcd
  cluster management.
- `trctl init/join/reset/upgrade` complete, with preflight checks and rollback.
- Backup and restore, with a recovery runbook.
- Events, log streaming, dashboards, alerts.
- Proxy groups: Velocity/BungeeCord fronting.

Current state: shipped as v0.3.0 - etcd-backed leader election with
multi-replica correctness and agent failover, `trctl backup|restore`,
`trctl reset node`, `trctl init|join --check`, `trctl upgrade`, the
`minecraft.velocity` runtime, a ProxyGroup controller that creates member
servers plus the Velocity proxy, alert rules and the
[operations guide](../operations.md).

## 1.0 — Stable

- `io.github.sodinq.territory/v1` frozen, with conversion from the alpha versions.
- User-defined roles and audit logging.
- One minor version of compatibility for agents and extensions.
- A documented performance envelope.

## 1.2 - Recovery

**Demo:** kill the node running `survival`; a replacement allocation on
another node restores the latest world snapshot automatically, and
`trctl world restore` rolls back to a chosen snapshot.

Current state: shipped as v1.2.0 - control-plane world store and
`WorldSnapshot` v1 metadata, chunked mTLS snapshot upload/download with direct
shared-store mode, full world archives (regions, playerdata, stats,
advancements, nether/end), stop/delete/on-demand snapshots, automatic restore
of the newest snapshot on replacement, explicit restore, retention pruning
with `FreshWorld` warnings, `trctl world snapshot|list|restore|import|export`,
backup restore dry-run and rollback, and updated operations runbook.

## 1.3 - Content

**Demo:** a Workload manifest declares a Paper plugin (URL + SHA-256), a
`server.properties` overlay and a config file; after `trctl apply` the server
starts with the plugin loaded from the artifact cache; an extension package
with a subdirectory installs only if its ed25519 signature verifies when
`require_signature = true`.

Current state: shipped as v1.3.0 - declarative Workload `file` overlays and
`content` locks resolved by provider extensions (`content.modrinth` maps
plugins/mods to `plugins/`/`mods/` with exact versions and checksums), content
cache and symlink-safe staging before `Prepare`, Java multi-version discovery,
nested extension packages with package-wide digest and ed25519 signing, and
positional world import alongside the 1.2 snapshot export/import store.

## Not planned

- **Live migration** of a running server. Moving a world means stopping the
  server. Rescheduling after failure is supported; seamless handover is not.
- **A web UI in core.** The API is the product.
- **Non-Minecraft workloads.** The runtime contract is Minecraft-shaped on
  purpose.
- **Being a Kubernetes operator.** Different weight class, different problem.
