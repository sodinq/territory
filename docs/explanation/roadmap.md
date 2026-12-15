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

Current state: the loop runs end to end - `trctl init`, `trctl join`, a
workload, a real Paper server started and restarted by the agent. What is
still missing: log streaming and events (T16), the transactional scheduler
bind (T06), and release packaging (T18). The [tutorial](../tutorial.md) covers
the dev path.

## 0.1.x — Hardening

No new features; what usage demands.

- etcd integration tests, watch resume after compaction.
- Agent restart adopts its running processes instead of reporting them failed.
- `trctl apply` for JSON objects with server-side dry-run.
- API rate limits and request budgets.

## 0.2 — Extensions

- Runtimes as out-of-process extensions behind the existing gRPC contract.
- Dynamic resource kinds: extensions register kinds, the API serves them with
  JSON Schema validation.
- Extension host: install, upgrade, rollback, capability grants.
- A second runtime, proving the contract is real.

## 0.3 — Operations

- High-availability control plane: multiple API servers, leader election, etcd
  cluster management.
- `trctl init/join/reset/upgrade` complete, with preflight checks and rollback.
- Backup and restore, with a recovery runbook.
- Events, log streaming, dashboards, alerts.
- Proxy groups: Velocity/BungeeCord fronting.

## 1.0 — Stable

- `territory.io/v1` frozen, with conversion from the alpha versions.
- User-defined roles and audit logging.
- One minor version of compatibility for agents and extensions.
- A documented performance envelope.

## Not planned

- **Live migration** of a running server. Moving a world means stopping the
  server. Rescheduling after failure is supported; seamless handover is not.
- **A web UI in core.** The API is the product.
- **Non-Minecraft workloads.** The runtime contract is Minecraft-shaped on
  purpose.
- **Being a Kubernetes operator.** Different weight class, different problem.
