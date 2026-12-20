# Changelog

## v1.3.0 - 2026-12-20

**Added**

- Workload v1 declarative content: `spec.files` and `spec.plugins`
  (`path`, `url` or `text`, `sha256`), HCL `file`/`plugin` blocks. Remote URLs
  require a lowercase SHA-256; inline text is capped at 256 KiB per entry and
  1 MiB per workload; at most 128 entries. Validation rejects absolute paths,
  `..`/`.`/empty segments, backslashes, colons, NUL, duplicate destinations,
  and file/directory prefix collisions. Scheduler copies the entries onto
  Allocations; golden fixtures and `Workload.Validate` cover the new fields.
- Agent content delivery: shared artifact cache at
  `<agent data-dir>/artifacts/content/<sha256>` with digest verification,
  temp+rename writes, dedupe/reuse across replicas and allocations, and
  concurrent-fetch locking. All remote entries are prefetched before staging;
  staging runs after world restore and before runtime `Prepare`, writes atomically
  per file, refuses symlinked target paths/files, and never replaces an
  allocation's content with a failed checksum/size download.
- Content changes are part of allocation template comparison and roll out via
  the existing strategy; config overlays (`server.properties`) merge with
  runtime-generated settings; tests cover cache reuse, path/symlink escapes,
  rollback on failed download and end-to-end staging before runtime.
- Compatibility window rolls to 1.3: accepts agents `1.2.x` and `1.3.x`,
  refuses 1.1.x with upgrade guidance.
- Extension packages now support subdirectories: recursive read/install/upload
  and download with explicit `X-Territory-Path` portable slash paths (legacy
  flat multipart packages remain accepted), path/symlink/duplication checks,
  nested entrypoints, and a package digest covering `extension.hcl` plus every
  file excluding `extension.sig`; re-installing the same version with changed
  files is refused.
- Extension signing: deterministic ed25519 signatures over
  `territory-extension-v1\n<package digest>`, `extension.sig` storage,
  `trctl extension sign <dir> --key <pem>` (creates a new PKCS#8 key and prints
  the public key if missing), signature-preserving package download/agent
  install, `extensions { require_signature, trusted_keys }` config (file paths
  or `base64:` raw keys, multiple keys for rotation), strict enforcement
  refusing unsigned/untrusted uploads with 422, custom error messages naming
  `extensions.trusted_keys`, and `spec.signed`/`spec.signerKey` plus `SIGNED`
  (`no`/`yes`/`unverified`) in `trctl extension list`.
- `trctl world import` also accepts positional `<workload> <archive>` alongside
  `--workload`/`--file`; the snapshot-based import/export workflow remains
  covered by E2E tests and docs.

- Content providers and content locks: Workload `spec.content` lists
  `provider` + `plugin`/`mod` project name + exact version (repeatable HCL `content "content.modrinth" {
  ... }` blocks, one per provider) instead of CDN URLs/checksums. The
  shipped `content.modrinth` control-plane extension resolves Modrinth versions
  (game version + loader from Workload runtime/version), picks the primary file,
  verifies SHA-512 from the Modrinth API and sets the target path (`plugins/` for
  plugins, `mods/` for mods) through the new `PATCH_METADATA` controller write
  (metadata merge without changing spec/generation). Workloads wait for all locks
  (`ContentPending` events), then scheduler copies resolved files into
  Allocations and rolls on lock changes; core accepts `sha512` with `sha256`
  optional for provider-resolved remote content and still validates paths,
  checksums and staging. `just extension-packages` builds
  `content.modrinth`; direct `file`/`plugin` entries remain low-level.
- Java discovery: agent reports sorted distinct JDK majors discovered from
  `JAVA_HOME`, all `PATH` entries, `/usr/lib/jvm`, macOS JDK dirs and common
  Windows vendor install folders; runtime extensions receive `JAVA_HOME` when
  set. Java locator prefers the exact requested major then highest newer major.

**Notes**

- The artifact cache is content-addressed and has no automatic GC in 1.3;
  size node data disks for the plugin set and remove unused digests manually
  while no allocation on that node can start from them.
- Extension signing enforcement is opt-in (`extensions.require_signature`);
  unsigned 1.0 packages remain installable when strict mode is off. Private
  signing keys stay on the signing workstation; `trusted_keys` accepts file
  paths or `base64:` raw public keys.

## v1.2.0 - 2026-12-20

The recovery release: server worlds survive node loss through control-plane
snapshots, replacements restore automatically on another node, explicit
snapshot restore rolls a world back, backups dry-run before writing and roll
back on failure.

**Added**

- `WorldSnapshot` v1 kind (`worldsnapshots`, cluster-scoped, no status
  subresource; golden snapshots updated), content-addressed control-plane
  world store (`worlds { dir }`, `--worlds-dir`; atomic temp+fsync+rename,
  streaming SHA-256/size verification, dedupe, 0600), and
  `AgentService.PutWorldSnapshot` / `GetWorldSnapshot` chunked mTLS RPCs with
  node-certificate identity. Metadata is created only after a verified upload;
  audit record `snapshot`, HTTP writes refused (`405`). Relay chunks are 1 MiB
  and archives are uncompressed `tar`; direct mode (`header.direct` /
  `request.direct`) lets agents sharing a mounted `worlds.dir` write/read
  blobs directly and sends only metadata over gRPC.
- World archive/restore (`internal/agent/worldfiles`) covers the complete
  world payload: `level.dat`, `region/`, `entities/`, `poi/`, `data/`,
  `playerdata/`, `stats/`, `advancements/`, `datapacks/`, and
  `<world>_nether` / `<world>_the_end` (level-name from `server.properties`).
  Server jars, plugins, logs and properties are excluded. Deterministic tar
  (zero mtimes/modes) enables content dedupe; restore verifies SHA-256/size,
  rejects absolute/`..`/outside-world/symlink entries, extracts to staging and
  swaps atomically without clobbering existing world data.
- Agent lifecycle hooks snapshot before a gracefully stopped allocation becomes
  terminal (stop/delete/drain/rollout) and restore the newest snapshot before
  `Prepare` (shared direct store or relayed), with `FindWorldSnapshot` RPC
  (also exact-name lookup) and agent proto updated. `FindWorldSnapshotResponse`
  reports the snapshot `source_node`.
- `trctl world list` (alias `ls`) with snapshot columns and
  `trctl world export <snapshot> --file` streaming through cluster-admin-only
  `GET .../worldsnapshots/{name}/archive` to a 0600 atomic temp+rename file;
  `trctl world import` hashes/streams to `POST .../worldsnapshots/archive`
  with declared SHA-256/size verified server-side; `trctl world snapshot
  <workload> [--ordinal]` stops the replica gracefully and waits for the new
  snapshot; `trctl world restore <snapshot>` recreates the replica with
  restore annotations and waits until Ready. `trctl get worldsnapshots` has
  snapshot-specific columns.
- Allocation status records restore provenance: `restoredSnapshot`,
  `restoredSnapshotSource`, and `freshWorld`; session status writes emit a
  `RestoredSnapshot` event when a restored allocation becomes Running.
- Snapshot retention: `worlds { keep = 3 }` (default 3, 0 disables) drives a
  leader-only pruner that removes older snapshots per workload/ordinal and
  deletes only payload blobs no snapshot references. A replacement with no
  snapshot records `freshWorld: true` and a `FreshWorld` warning event naming
  allocation and ordinal.
- Backup/restore hardening: `trctl restore --dry-run` (`POST
  /backup/restore?dryRun=true`) validates and reports counts/`--force`
  without writing; a failed restore write rolls back to pre-restore records
  with a bounded timeout and reports rollback failure.
- Node-loss recovery fix: the workload controller removes a `Failed`
  allocation whose Ready condition reason is `NodeLost` and schedules its
  replacement on a surviving node while leaving transient restart-backoff
  `Failed` states alone.
- Tests: world store, session transfer/direct mode, worldfiles path/truncation,
  agent restore exact snapshot/purge and fresh-world status, retention/shared
  blobs, CLI snapshot/restore/import/export, backup dry-run/rollback, and a
  two-node fake-runtime node-loss restore E2E. Compatibility window rolls
  forward: 1.2 accepts agents `1.1.x` and `1.2.x` (1.0 agents refused with
  guidance).

**Fixed**

- Minecraft runtimes stop gracefully on every platform: the supervisor sends
  `stop` on the server's stdin, waits for the JVM to exit within the grace
  timeout, and only kills if it hangs. This fixes Windows snapshots missing
  world region saves (Paper is no longer hard-killed during snapshot stops).
- Node registration now records the control plane's configured lease duration
  instead of a hardcoded 40s, so failover/recovery timing matches configuration.
- Allocation status-delete events no longer enqueue `Workload/` with an empty
  name and retry-loop the workload reconciler.

**Notes**

- Cut from 1.2: scheduled periodic snapshots (RPO is the last graceful stop,
  on-demand snapshot, or explicit restore) and optional package/CA backup
  bundling (preserve extension packages and the CA separately; keep the CA
  private key secret). The spec cut line allows both before release.
- `world restore` is allowed while running by stopping/recreating the replica
  (documented flow); it first takes a safety stop-snapshot of the current
  world.

## v1.1.0 - 2026-12-19

The fleet release: proxies route across nodes, rollouts and drains move
replicas under budgets, 1.0 alpha deprecation is removed as promised, and
etcd integration runs in CI.

**Added**

- Cross-node ProxyGroup: member allocation `status.endpoint` (`nodeAddress:port`)
  feeds the Velocity backend map and `try` order; only Running+Ready allocations
  with an endpoint are backends; unready/drained/failed members leave the list
  and rejoin when ready; removed members have their owned Workloads deleted;
  unchanged Workloads are not rewritten. Controller hosts now also watch the
  status subresource of declared kinds, the example manifest declares an
  Allocation `resource` block, and example proxygroup uses ControllerHostService
  reads.
- Rolling updates: additive `WorkloadSpec.strategy` (`maxUnavailable`,
  `maxSurge`, `minReadySeconds`; defaults 1/0/0), staged replacements that wait
  for Ready/minReadySeconds, temporary surge allocations for `maxUnavailable=0`,
  content-based staleness so scaling does not restart survivors, and allocation
  readiness (non-obvious `maxUnavailable=0` without surge is rejected).
- Node operations: `trctl cordon`, `trctl uncordon` and `trctl drain` (accepts
  `drain node <name>` or `drain <name>`): drain cordons, evicts allocations,
  waits for off-node Running+Ready replacements up to `--timeout` (default 2m),
  reports pending Workloads on timeout and leaves the node cordoned; `--force`
  evicts without waiting; reruns are idempotent.
- Node advertise address and allocation endpoints: the agent resolves a
  routable address (`territory-agent --address`, `TERRITORY_ADDRESS`,
  `cluster.hcl` `agent.address`, or auto-detected non-loopback interface;
  loopback only explicit), sends it in `RegisterRequest.address` (additive
  proto field), and it lands in `Node.spec.address`; invalid addresses are
  refused with `422`/`InvalidArgument`. `trctl join --address` carries it into
  the unit/command.
- `Allocation.status.endpoint` (`host:port` from node address + effective
  server/network/default port) written with allocation status, and the
  allocation `Ready` condition driven by runtime readiness (supervisor records
  when its ready-address probe accepts; agent reports `ready` in
  `AllocationStatus` as an optional proto field; 1.0 agents without the field
  are treated as ready once Running).

**Removed**

- The deprecated `v1alpha1` view and everything that existed to serve it:
  `api/v1alpha1` types/aliases/conversion/fixtures, the registry legacy view
  and `NewWithoutLegacy`, legacy HTTP routes and extension package routes,
  `control_plane { legacy_v1alpha1 }`, `POST /upgrade/migrate`, `VerbMigrate`
  and `trctl apply` acceptance of `v1alpha1` manifest versions. 1.1 serves
  only `io.github.sodinq.territory/v1`; legacy API paths answer `404`.

**Changed**

- Compatibility window rolls forward: 1.1 accepts agents `1.0.x` and `1.1.x`;
  `0.3.x` agents are refused at Register with the usual message naming both
  versions and the accepted window. `trctl upgrade --api-version v1` explains
  that 0.3 records must be migrated with a 1.0 control plane first, then
  upgraded to 1.1. Docs (compatibility, HTTP API, cluster, CLI, migration
  guide, contributing) updated for the removal; dev version `v1.1.0-dev`.

## v1.0.0 - 2026-12-19

The stable release: the API is frozen at `io.github.sodinq.territory/v1` with
one minor of compatibility, roles and audit are data, and the performance
envelope is measured and published.

**Added**

- Benchmark suite (`internal/bench`, `just bench`): fixed scenario covering
  API create/get/list p50/p99 over HTTP with an in-memory store, watch fan-out
  (8 watchers x 200 writes), scheduler plan (50 nodes x 200 replicas), agent
  heartbeat (lease + 20 allocation status writes) and storage put/get/delete
  throughput (in-memory, plus etcd via `TERRITORY_BENCH_ETCD`); writes measured
  figures to `docs/explanation/performance.md`, checks the documented envelope
  with a 2x tolerance and fails on a miss; `just verify` runs a fast smoke
  envelope test.
- Extension process isolation: `extensions { run_as = "<user>" }` (control
  plane) and `territory-agent --extension-run-as <user>` (agents) on Linux/Unix
  resolve or create the unprivileged account, give it the package/socket
  directories, launch with `SysProcAttr.Credential` and restrict both sockets
  to mode `0600`; unknown uncreatable users and unowned directories fail
  startup with actionable messages, Windows refuses the option, and the
  default stays the current user. Threat model documented in
  `docs/reference/extensions.md`.
- Documentation: `docs/migrations/0.3-to-1.0.md` migration guide,
  `docs/reference/rbac.md` role reference, `docs/reference/audit.md` audit
  query reference, `docs/explanation/performance.md` envelope page,
  `docs/explanation/compatibility.md` policy, a v1 change checklist in
  `docs/contributing.md`, and the HTTP API deprecation/change policy; site
  published to GitHub Pages via `.github/workflows/pages.yml`.
- One-minor compatibility window (`internal/compat`): `AgentService.Register`
  accepts the control plane's own release and the previous release (1.0
  accepts `0.3.x` and `1.0.x`), refuses older or newer agents with gRPC
  `FailedPrecondition` naming both versions, the accepted window and which
  side to upgrade; extension `Describe` keeps accepting `host_api = "v1"`
  (omitted still allowed) and refuses other versions naming the supported one.
  Policy documented in `docs/explanation/compatibility.md`.
- Controller extension reads: `territory.controller.v1.ControllerHostService`
  (`Read`, `List`, `Watch`) served by the host on
  `TERRITORY_EXTENSION_HOST_SOCKET`; gated by `resources.read` /
  `resources.watch`, kinds limited to the manifest's `resource` blocks and
  `writes`, label-selector filtering, watch cancellation closes the storage
  watch; refusals logged and returned as `PermissionDenied`; Go helpers in
  `controllerhost` (`OpenHost`, `Read`, `List`, `Watch`).
- User-defined `Role` objects (`api/v1` `Role`, HCL `role "<name>" { rule { ... } }`,
  `trctl get roles`): rules grant verbs/kinds/name patterns and never write
  `Role`/`BootstrapToken`/`AuditRecord` or cluster-admin verbs; certificates
  carry `territory:role:<name>` via `trctl token create --role`, `trctl join`
  validates the role and issues the group, and the RBAC authorizer reads
  stored Roles per decision so changes apply without restart.
- `AuditRecord` (`api/v1`, stored under `/territory/audit/`): one record per
  mutating HTTP request (create/update/status/delete/restore/join/migrate/
  extension install) and per agent allocation status write, with a buffered
  queue and `territory_apiserver_audit_dropped_total`; records are
  append-only over HTTP (405), queried by cluster-admin only via
  `GET /apis/.../v1/audit` and `trctl get audit [--user] [--since] [--kind]`,
  and pruned by the retention controller (`audit { retention = "168h" }`).
- API rate limiting (`server { rate_limit { requests_per_second, burst } }`):
  per-identity token buckets with a separate source-address bucket for
  `/bootstrap/join`, `429 TooManyRequests` with `Retry-After`, and
  `territory_apiserver_rate_limited_total{endpoint}`; alerts
  `TerritoryAuditDropped` and `TerritoryRateLimited` added to
  `examples/observability/alerts.yml` and the operations runbook.
- `api/v1` holds the frozen 1.0 resource types and their JSON wire format;
  golden snapshots in `api/v1/testdata/golden/` fail on any tag or field shape
  change, and `api/v1` never imports the deprecated package.
- `api/v1alpha1` is now the deprecated view over `v1` with explicit
  conversion (`ConvertToV1`, `ConvertFromV1`, `ConvertDocument`) and 0.3
  fixtures; round-trips preserve every field and status documents keep their
  metadata+status shape.
- Dual serving: built-ins are served at `io.github.sodinq.territory/v1`
  (preferred in discovery) and at the deprecated `v1alpha1` view, which
  discovery marks `"deprecated": true` and which
  `control_plane { legacy_v1alpha1 = false }` removes ahead of its deletion in
  the release after 1.0. Writes through `v1alpha1` (including status writes)
  are converted and stored as `v1`; reads answer with the requested version.
  Extension package routes are registered under both prefixes while the legacy
  view is on.
- `trctl upgrade --api-version v1` (backed by `POST /upgrade/migrate`,
  cluster-admin only) rewrites stored `v1alpha1` records to `v1`, reports
  per-kind migrated counts plus already-current and skipped counts, and is
  idempotent. `trctl apply` also accepts `v1alpha1` manifest apiVersions and
  stores them as `v1`.

**Changed**

- Breaking: the API group and label/finalizer prefix move off the unowned
  `territory.io` domain to the project's GitHub Pages address
  `sodinq.github.io/territory` (one Pages site per user, projects under
  `/territory`), written in reverse DNS with the project last:
  `io.github.sodinq.territory`. Built-in kinds are served canonically at
  `io.github.sodinq.territory/v1` (with the deprecated `v1alpha1` view still
  served for one minor), territory's labels and finalizers use
  `io.github.sodinq.territory/...`, and the example ProxyGroup kind lives under
  it as `networking.io.github.sodinq.territory/v1`. Storage keys
  (`/territory/...`), metric names, extension ids and binary names are
  unchanged; stored objects remain readable (records carry the canonical v1
  version after migration), but clients must switch `apiVersion` and label
  selectors.

**Upgrade notes**

- Upgrading from 0.3: follow `docs/migrations/0.3-to-1.0.md` - back up,
  upgrade agents (0.3 agents remain accepted for the one-minor window),
  upgrade the control plane, then run `trctl upgrade --api-version v1` to
  rewrite stored records and confirm it reports `nothing to migrate` on a
  rerun. New optional settings are `control_plane.legacy_v1alpha1`,
  `audit.retention`, `server.rate_limit` and `extensions.run_as`; defaults
  keep existing behaviour (audit retains 168h, rate limiting and run_as are
  off).

## v0.3.0 - 2026-12-18

The operator release: several control planes with one leader, backup and
restore, node reset, upgrade preflight, alert rules and a runbook, and proxy
groups that front real servers with Velocity.

**Works**

- Preflight checks: `trctl init --check` reports cluster name, PKI directory,
  existing CA / `--force`, endpoint `host:port` validity and unit directory;
  `trctl join --check` reports token shape, data directory, node name, labels,
  unit directory and control-plane reachability without redeeming the token or
  writing files. A failing `trctl init` now rolls back everything the run
  created (only paths that did not exist before; the whole directory when it
  created it).
- `trctl upgrade`: read-only preflight reporting the control plane version,
  storage reachability and every agent's version grouped by node, warning when
  agents differ from the control plane; changes nothing (rolling restart stays
  manual and documented).
- `trctl reset node <name> [--force]`: removes one Node, its lease and the
  allocations bound to it. Refused while active allocations exist (any phase
  other than `Succeeded`/`Failed`), naming them; `--force` deletes those
  allocations first (the agent stops their processes). Certificates stay on
  the machine; the operator stops the agent, re-joins and starts it again.
- Backup and restore: stores implement an optional `BackupStore` capability
  (`Dump`, `PutRaw`, `DeleteAll`, implemented by etcd and the in-memory store);
  `GET /backup` exports every record under `/territory` as a formatted JSON
  document (format version 1, `{key, data}` records), `POST /backup/restore`
  applies one, refusing a non-empty cluster unless `?force=true` (then deletes
  existing records first). Both need the admin-only `backup`/`restore` verbs.
  Invalid keys (outside `/territory`), duplicates, non-JSON data and unknown
  format versions are rejected with `422`. `trctl backup --file <path>` writes
  atomically (0600) and `trctl restore --file <path> [--force]` validates before
  sending; extension package directories are not in the document (re-install
  them after restoring onto a new control plane).
- Multi-replica correctness: every API server (and every `--no-api` control
  plane) runs `api.WatchDefinitions`, a list+watch loop that keeps its kind
  registry in step with `ResourceDefinition` changes made through any replica;
  a kind created on one replica is served by all without a restart.
- Agent failover across replicas: `--control-plane` accepts a comma-separated
  list of agent gRPC endpoints (sessions cycle through them on each
  reconnect), and `--api-server` a list of HTTP endpoints (extension listing
  and package download fail over to the next reachable one).
- Fixed: an agent session whose stream broke (control plane killed or
  partitioned) hung forever because the receive loop did not cancel the
  session — it now ends the session, logs the error and reconnects, moving to
  the next control-plane endpoint when one is configured.
- `minecraft.velocity` runtime extension: papermc-style Fill v3 download of the
  Velocity proxy (newest stable build, SHA-256 verified, pre-placed jar wins),
  `velocity.toml` written from the allocation's `minecraft.velocity` extension
  config (`backends`, optional `try`) with bind and MOTD from the allocation,
  `java -jar` without `nogui`. The Fill downloader (retry with Range resume,
  checksum verify, cache) moved to `internal/agent/runtime/papermc` and is
  shared with Paper; `cmd/territory-runtime` serves the new runtime and
  `just extension-packages` also builds `dist/extensions/minecraft.velocity/0.1.0/`.
- ProxyGroup controller now fronts real members: every member becomes a member
  server Workload (`<group>-<member>`, Paper, ports `base+1+i`) and the proxy
  is a Velocity Workload (`proxy-<group>`, port `base` from optional
  `spec.port`, default 25565) carrying the backend map and try order in its
  `minecraft.velocity` extension config. Duplicate or invalid member names and
  port overflow are reported instead of written. Deleting the group deletes
  the proxy and every member Workload; controller deletions now carry the last
  observed object JSON (protocol comment updated, `controllerhost` passes it
  through) so a controller can name what it created.
- Leader election: `internal/election` (`Elector`, `Drive`, `Single`) with an
  etcd session-lease elector (`clientv3/concurrency`, key
  `/territory/election/control-plane`, 15 s TTL). `territory-server` runs the
  controllers and the control-plane extension supervisor only inside the
  leadership term context: losing the lease cancels it, stops them, and
  re-campaigns. API server and agent gRPC service run on every replica.
  `control_plane.leader_election` defaults to `true`; `false` bypasses the
  election, and an in-memory store (`--dev`) always leads. Shutdown waits for
  leader-only work to stop.
- Observability: new gauges `territory_control_plane_leader`,
  `territory_storage_up` (etcd probe every 15 s) and `territory_node_ready`
  (per node, by the node reconciler); `examples/observability/alerts.yml`
  carries Prometheus alert rules for no leader, node not ready, reconcile
  errors, storage unavailable and API 5xx, each with a runbook URL, and
  `prometheus.yml` loads them.
- Docs: `docs/operations.md` (operator how-to) covers HA topology, leader
  failover, backup/restore, node reset, rolling upgrade and one section per
  alert; `docs/reference/cli.md` and `docs/reference/http-api.md` document the
  new commands, metrics and backup endpoints.

**Fixed**

- Node status write race: `UpdateStatus` with an expectation of 0 (the
  `StatusRevision` of a fresh object) is now create-only rather than
  unconditional, and the agent session re-reads and merges when the node
  controller wins that first write; previously a fresh node could lose its
  `status.agent` (version, runtimes) to a concurrent controller write. Callers
  that intentionally overwrite without a read pass `resource.AnyStatusRevision`.

**Known limitations**

- etcd stays external (no embedded or managed etcd).
- Restore is not one transaction: a failure part way leaves partial state, so
  take a backup before a forced restore. Backups hold `/territory` records
  only — not the cluster CA, not extension package directories.
- Extension package directories live on each control plane's disk: with
  several replicas, share the directory or install on each one.
- `trctl upgrade` is a preflight; the rolling restart is manual. `trctl
  reset` removes a node's objects, not the certificates on the machine.
- ProxyGroup backends are addressed as `127.0.0.1:<port>` (single host);
  removing a member from the list leaves its Workload until the group is
  deleted.
- Controller extensions get the watched object in the request and can write
  declared kinds; there is no read/watch RPC for other objects yet.
- Extensions run as the host's user over a Unix socket without a separate
  sandbox; packages are flat directories; RBAC has no per-kind rules.
- No live migration of running servers; no rate limiting; etcd integration
  tests are not run in CI (`just test-etcd` locally).

**Prerequisites**

- Go 1.25+ to build; `just` optional; `uv` for the docs site.
- etcd 3.5+ (external) for anything durable; Docker for the local test
  environment and etcd integration tests.
- A JDK on each node (21+) for Minecraft servers and Velocity; runtimes
  download their jars unless one is pre-placed.

## v0.2.0 - 2026-12-17

Extensions become real: kinds defined at runtime, and runtime and controller
extensions as separate processes that `trctl extension` installs, upgrades and
removes.

**Works**

- `ResourceDefinition` establishes a kind at runtime: discovery, CRUD,
  list/watch, label selection, status subresource and storage under
  `/territory/resources/<group>/<version>/<plural>/`.
- JSON Schema (draft 2020-12) validation of a runtime kind's `spec`; a
  violation answers `422 Invalid` with the failing field path. A definition
  whose schema is missing or broken stays `Invalid` and its kind is not served.
- HCL manifests for `resourcedefinition` blocks and runtime kinds; nested
  blocks become arrays, `jsonencode` is available, and `trctl get`,
  `describe`, `delete`, `apply` and `get -l` resolve runtime kinds through
  server discovery.
- Deleting a definition while its instances exist is refused (`409 Conflict`)
  with the count; `status.instanceCount` follows instance create and delete.
- Extension packages: `trctl extension install|upgrade|list|uninstall` uploads
  a package directory to the control plane (`POST
  /apis/territory.io/v1alpha1/extensions/{name}/package`), which installs it
  under `<extensions_dir>/<id>/<version>/`, checks the entrypoint checksum,
  keeps old version directories for rollback, and records the `Extension`
  object. Uninstall is refused while workloads or resource definitions depend
  on the extension.
- Extension host (`internal/host`): launches an installed entrypoint in its
  own process group with a Unix socket and only the `TERRITORY_EXTENSION_*`
  environment, verifies the `Describe` answer (runtime id, host API version,
  declared capabilities) before trusting it, and restarts the process with
  backoff, reporting `Running`/`Degraded` transitions. `runtime.Prepare` now
  carries `ready_address` over gRPC.
- Capability grants: manifests may only `requires` grants from the host
  catalogue (`filesystem.workload-dirs`, `filesystem.artifact-cache`,
  `resources.read|write|watch`); runtime calls refuse without
  `filesystem.workload-dirs`, the node caches are hidden without
  `filesystem.artifact-cache`, and `Prepare` rejects a launch dir or artifact
  path outside the directories it was handed.
- Agent runtime extensions: the agent discovers packages under
  `<data-dir>/extensions/<id>/<version>/` (`--extensions-dir` overrides),
  takes the highest version per id, registers it under the manifest id
  (superseding a built-in runtime of the same name), and starts its host;
  the node reports the runtime name in `status.agent.runtimes`.
- Docs: `docs/authoring-extensions.md` walks through writing a runtime
  extension (`runtimehost`), a controller extension (`controllerhost` +
  `writes = [...]`), packaging via `just extension-packages`, installing with
  `trctl extension`, and testing locally; the capability catalogue on
  `docs/reference/extensions.md` marks which grants are enforced and which are
  reserved in 0.2.
- ResourceDefinition lifecycle controller: adds the protection finalizer
  `territory.io/resourcedefinition-protect` to every definition, finishes
  deletions once no instances remain (phase `Terminating`, condition
  `Established=False/Terminating` with the count while instances exist, and
  the kind stays served during termination so its instances remain
  deletable), re-counts `instanceCount` on a 30 s resync, and removes the kind
  from the shared registry when the object is gone. A delete that races an
  instance create can no longer orphan instances.
- Agent extension status writeback: the agent sends each extension host
  transition (`ExtensionStatus` on the agent session); the control plane merges
  per-node reports into `Extension.status` — `installedNodes`, `phase`
  (`Running` while any node runs, `Degraded` with the failing reason otherwise),
  `message` prefixed with the node, `conditions` — ignoring reports about a
  version the control plane has moved past. Reports are re-sent on every
  session so a reconnect restores the view.
- Example controller extension: `cmd/territory-extension-proxygroup` answers
  `ProxyGroup` changes through `internal/controllerhost` and the reconciler in
  `internal/proxygroup` — a group with members becomes one `Workload`
  (`proxy-<group>`, owner reference, `network.proxyGroup`, member count in the
  MOTD), an empty group only logs why it made nothing, a deleted group deletes
  its Workload. `just extension-packages` also builds
  `dist/extensions/networking.proxy/0.1.0/`, and
  `examples/resourcedefinition-proxygroup.hcl` now records
  `owner_extension = "networking.proxy"`.
- Controller extensions: `proto/territory/controller/v1` (`ControllerService`
  with `Describe` and `Reconcile`), a controller loop in the control-plane
  supervisor that watches the kinds an extension's `resource` blocks declare,
  calls `Reconcile` one object change at a time and applies the answered writes
  (`APPLY` create-or-update, `UPDATE_STATUS`, `DELETE`). Writes are refused
  without the `resources.write` grant and for kinds the manifest does not
  declare; `writes = ["Kind"]` in `extension.hcl` grants extra kinds; `requeue`
  retries after a second.
- Runtime extensions as processes: `internal/runtimehost` serves a
  `runtime.Runtime` over the extension socket (the mirror of the host's gRPC
  client), and `cmd/territory-runtime` serves `minecraft.paper` or
  `minecraft.vanilla` depending on the extension id. `just extension-packages`
  builds installable package directories under `dist/extensions/<id>/<version>/`
  from `examples/extension-paper.hcl` and `examples/extension-vanilla.hcl`.
- `minecraft.vanilla` runtime: downloads Mojang's server jar through the
  version manifest v2, verifies the published SHA-1, caches it under
  `<artifact_dir>/vanilla/<version>/server.jar` (a pre-placed jar skips the
  network), and launches it like Paper. Shared server-files/command/env
  helpers moved to `internal/agent/runtime/minecraft`.
- Control-plane extensions: `territory-server` supervises every `Extension`
  with `platform = ControlPlane` from its extensions store — starts the
  package entrypoint under the extension host, restarts it with backoff, and
  writes the process state back (`Running` with `pid N`, `Degraded` with the
  reason and message, `observedGeneration` tracking the spec) — and stops it
  when the object is deleted or upgraded. Invalid or missing packages are
  reported `Degraded`/`Invalid`/`StartFailed` with the cause.
- Package distribution: `GET /apis/territory.io/v1alpha1/extensions/{name}/package`
  streams an installed version back in the upload's multipart layout
  (`?version=` for older versions). The agent syncs `platform = Agent`
  Extension objects every 15 s (`--api-server`, derived from
  `--control-plane` by default): downloads and installs packages, rolls over
  on upgrade, and stops/removes on uninstall. Node certificates may list
  extensions and download packages; writes stay cluster-admin.

**Fixed**

- JSON responses declared a `Content-Length` one byte shorter than the body,
  so every response dropped its keep-alive connection and a POST or DELETE
  reusing it failed with `EOF`.
- In-memory watch matching only recognised the built-in key prefix.
- `trctl` on Windows walked the process table before every command (cobra's
  mousetrap check), costing a few hundred milliseconds per invocation and
  printing a splash screen on a double-click launch; disabled.
- Extension packages on Windows: the host resolves `<entrypoint>.exe` for the
  platform-neutral manifest name (package build, store commit, CLI check and
  process launch all agree), and the host resolves package and socket
  directories to absolute paths so a relative `extensions_dir` works.

**Known limitations**

- Single control plane only: one API server, scheduler and controller process;
  no leader election and no HA etcd management. A second control plane does
  not pick up `ResourceDefinition` or `Extension` changes made on the first.
- Extensions run as the host's user, in their own process group over a Unix
  socket, but without a separate user or filesystem sandbox; a controller
  extension has no read or watch RPC yet beyond the object it is asked about.
- Extension packages are flat directories (no subdirectories).
- `platform = "control-plane"` extensions run only on the control plane that
  installed them; agents fetch `platform = "agent"` packages from the API.
- Resource kinds defined at runtime are cluster-scoped only; RBAC has no
  per-kind rules, so writing them needs cluster-admin.
- `trctl upgrade` / `trctl reset` are not implemented.
- Windows/macOS nodes are untested for the agent (Linux is the target); the
  control plane, CLI and extension host build and test on all three.
- No rate limiting on the API or the join endpoint.
- The etcd integration tests are not run in CI; run `just test-etcd` locally.

**Prerequisites**

- Go 1.25+ to build; `just` optional.
- A JDK on each node (21+ for Minecraft 1.21.x); the runtimes do not install
  one. `minecraft.vanilla` and `minecraft.paper` download their server jar
  from Mojang/PaperMC unless a jar is pre-placed.
- etcd for anything durable; `--dev` uses an in-memory store and says so.

## v0.1.0 - 2026-12-16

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
