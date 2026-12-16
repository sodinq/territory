# Changelog

## v0.1.0 — not yet tagged

The first end-to-end version: one node, one real Minecraft server, driven from
the CLI.

**Works**

- `trctl init` writes the cluster CA, a serving certificate (SANs from
  `--endpoint`) and an admin certificate; `--unit-dir` writes a systemd unit.
- `trctl token create|list|revoke` and `trctl join` — a token is redeemed at
  `POST /bootstrap/join` for a `system:node:<name>` certificate, written under
  `<data-dir>/pki`, and the node is registered with the token's labels.
- API server with CRUD, list, watch (`?watch=true`, resumable), discovery,
  `/healthz`, `/readyz`, `/version`, `/metrics`, mTLS, and RBAC
  (cluster-admin, operator, viewer, agent).
- Scheduler: readiness, cordon, node selector, capacity and runtime filters;
  least-allocated and spread scores; atomic binding of a replica set.
- Controllers: node (lease → phase), workload (replicas → allocations, status,
  unschedulable reasons), allocation (node loss, stops, cleanup).
- Agent: gRPC session over mTLS, heartbeat lease, status reports, log
  forwarding, jittered reconnect, Paper runtime (PaperMC v3 API, checksummed
  download with Range resume, pre-placed jar wins), supervisor (own process
  group, log capture, restart policy with backoff, graceful stop, readiness
  probe).
- `trctl apply|get|describe|delete|logs|version`; cron-free dev mode and a
  TLS dev mode with `--pki-dir`.
- Observatory: Prometheus metrics on the API server, per-allocation log ring
  (256 KiB) served on `GET …/allocations/{name}/logs?tail=&follow=`.

**Known limitations**

- Single control plane only: one scheduler/controller process, no leader
  election, no HA etcd management. Over-commit between concurrent schedulers is
  prevented by single-writer election, not by node reservations.
- Extensions are in-process and compiled in (`minecraft.paper` only); dynamic
  resource kinds and the out-of-process extension host are 0.2.
- `trctl upgrade` / `trctl reset` are not implemented.
- No events API and no Grafana dashboards; `trctl get events` does not exist.
- Windows/macOS nodes are untested for the agent (Linux is the target; the
  control plane and CLI build for all three).
- No rate limiting on the API or the join endpoint.

**Prerequisites**

- Go 1.25+ to build; `just` optional.
- A JDK on each node (21+ for Minecraft 1.21.x); the agent does not install one.
- etcd for anything durable; `--dev` uses an in-memory store and says so.
