# Operating a cluster

Tasks for running a territory cluster day to day: high availability, backup
and restore, node reset, rolling upgrades and what to do when an alert fires.
Field-by-field configuration is in the [cluster reference](reference/cluster.md);
commands are in the [CLI reference](reference/cli.md).

## Topology

| Component | Shape | Notes |
| --- | --- | --- |
| etcd | 3 or 5 nodes, external, TLS | `storage.etcd_endpoints` on every control plane; the single source of truth. |
| Control plane | 2+ `territory-server` replicas | All serve the API (`:9443`) and the agent gRPC service (`:9444`); exactly one holds leadership and runs controllers, scheduler work and control-plane extensions. Put the API behind a load balancer. |
| Agents | one per node | `--control-plane cp1:9444,cp2:9444` and `--api-server https://cp1:9443,https://cp2:9443`; the lists are tried in turn on reconnect, so any replica can disappear. |
| Extension packages | `<extensions_dir>/<id>/<version>/` on the control plane | The install request writes to the replica that handled it; with several replicas give them a shared directory (or install on each) so agents can download from any of them. |

`control_plane.leader_election` defaults to `true`. Set it to `false` only for
a deliberately unprotected single control plane.

## Leader election and failover

Exactly one replica holds leadership, an etcd session lease of 15 seconds on
`/territory/election/control-plane`. The leader runs the controllers, the
scheduler's reconcile work and the control-plane extension supervisor; the API
server and agent gRPC service run on every replica.

- Logs: `acquired leadership` / `leadership ended; campaigning again`.
- Metric: `territory_control_plane_leader` is 1 on the leader and 0 on
  followers.

When the leader dies or is partitioned its lease expires (up to 15 s), another
replica wins the campaign, starts its controllers and extension supervisor,
and agents reconnect to a surviving replica from their endpoint list.

To rehearse a failover: note which replica logs `acquired leadership`, stop it,
and watch the other replica log `acquired leadership` within the lease TTL.
`trctl get nodes` against the survivor shows nodes re-registering as `Ready`.

## Backup and restore

`trctl backup` exports every record under `/territory` as a JSON document;
`trctl restore` writes one back. Both need a cluster-admin certificate.

```console
$ trctl backup --file backup-$(date +%F).json
wrote 148 records to backup-2026-12-17.json
```

Included: nodes, workloads, allocations (with status), extensions (the
`Extension` objects), resource definitions, bootstrap tokens and events.
**Not included:** the cluster CA and certificates (run `trctl init` for the
new cluster), and extension package directories on the control plane's disk.

Restore procedure:

1. Take a fresh backup of the current cluster if it is not empty.
2. Stop writers: stop the control-plane replicas (or run against an empty
   cluster started from an empty etcd).
3. `trctl restore --file backup.json` into the empty cluster; if the cluster
   has records, restore refuses with the count — `--force` deletes existing
   records first (`trctl restore --file backup.json --force`).
4. Re-install extensions: `trctl get extensions` lists what the backup
   recorded; `trctl extension install <id> --source <package>` each one.
5. Start the agents. Nodes report `NotReady` until their agent session opens
   again; lease expiry and re-registration refresh them. Allocations come back
   as recorded, and the agents re-sync desired state on session open.

Caveats: restore writes records in order and is not one transaction — a failure
part way leaves a partial restore, so take a backup first. Restoring into a
cluster with a **different CA** means nodes must re-join (`trctl reset node`,
then `trctl join` on the machine).

## Reset a node

`trctl reset node <name>` removes a Node, its lease and the allocations bound
to it so the machine can re-join cleanly.

```console
$ trctl reset node node-02
Error: node "node-02" still has 1 active allocation(s): survival-2; delete them first or pass --force
$ trctl reset node node-02 --force
reset node "node-02": deleted 1 allocation(s), removed the node and its lease
```

1. Stop the agent on the machine (`systemctl stop territory-agent`).
2. `trctl reset node <name> [--force]` (other nodes are untouched).
3. Re-join: `trctl join <endpoint> --token <t> --data-dir /var/lib/territory
   --node-name <name>` — or keep the existing `<data-dir>/pki` and start the
   agent; it registers the Node again on connect.

## World snapshots and recovery

World snapshots are archived copies of a replica's world directories:
`level.dat`, `region/`, `entities/`, `poi/`, `data/`, `playerdata/`,
`stats/`, `advancements/`, `datapacks/`, and the `<world>_nether` /
`<world>_the_end` directories. Server jars, plugins, logs and
`server.properties` are excluded.

- **When snapshots are taken (1.2):** automatically when an allocation stops
  gracefully (rollout, drain, scale-down, allocation delete), before the
  allocation reports its terminal phase; on demand with `trctl world snapshot`;
  and as a safety snapshot before an explicit `trctl world restore`. Scheduled
  periodic snapshots were cut from 1.2, so a node crash or kill between
  snapshots loses changes since the last snapshot. The RPO is the last
  graceful stop, on-demand snapshot or explicit restore.
- **Where snapshots live:** metadata is a `WorldSnapshot` object in etcd;
  archive blobs are content-addressed by SHA-256 under `worlds.dir` on the
  control plane. Agents upload/download over their outbound mTLS gRPC stream
  by default (1 MiB chunks, uncompressed `tar`), or in **direct mode** when
  agents mount the same shared `worlds.dir` (`territory-agent --worlds-dir`):
  then the agent writes/reads the blob directly and only metadata crosses
  gRPC, which is the recommended path for multi-GB worlds.
- **HA control planes:** every control-plane replica must see the same
  `worlds.dir` shared volume; otherwise an upload through one replica cannot
  be downloaded by another. Agent nodes still need no shared filesystem for
  relay mode, only for direct mode.
- **Node loss:** the allocation controller marks allocations on a NotReady or
  gone node `Failed` with reason `NodeLost`; the workload controller deletes
  that allocation and schedules a replacement on a ready node (other transient
  Failed states during supervisor restart backoff are kept).
- **On-demand snapshot:** `trctl world snapshot <workload> [--ordinal N]` sets
  `spec.stop` on the allocation, waits for the agent's stop snapshot, and the
  controller recreates the replica. The request is a brief graceful restart.
- **Explicit restore:** `trctl world restore <snapshot>` annotates the workload
  (`io.github.sodinq.territory/restore-snapshot`/`restore-ordinal`); the controller
  stops the matching replica, creates its replacement with those annotations, and
  clears them once the new allocation is Running. The agent removes that replica's
  existing world dirs and restores the selected snapshot before `Prepare`. The
  restore also takes a stop snapshot of the current world first, so an accidental
  restore can itself be rolled back.
- **Restores:** a replacement allocation for the same workload and ordinal
  looks up the newest `WorldSnapshot` before the runtime prepares its work
  directory. It verifies SHA-256/size, rejects unsafe archive paths
  (absolute, `..`, symlinks, entries outside world dirs), extracts to staging
  and swaps atomically. Existing world data on a node is never overwritten.
  The allocation status records `restoredSnapshot` and
  `restoredSnapshotSource`; a `RestoredSnapshot` event is emitted when the
  restored allocation becomes Running. If no snapshot exists the server starts
  with a fresh world, allocation status records `freshWorld: true`, and the
  workload controller records a `FreshWorld` warning event naming the
  allocation and ordinal. Corrupt or path-unsafe archives fail the allocation
  with the error in status and a Failed event.
- **Retention:** `worlds { keep = 3 }` keeps the newest N snapshots per
  workload and ordinal; the leader prunes older `WorldSnapshot` records and
  deletes payload blobs no remaining snapshot references. `keep = 0` disables
  pruning. Size `worlds.dir` for `world size x keep x slots` (a 5 GB world
  with the default keep=3 is ~15 GB per slot).
- **Inspection:** `trctl world list` / `trctl get worldsnapshots` shows
  workload, ordinal, size, format, source node, reason and age.
- **Backup dry run:** `trctl restore --file backup.json --dry-run` validates a
  backup document and reports record counts and whether `--force` would be
  needed without writing. A restore validates the whole document before
  deleting anything; a failed write rolls back to the pre-restore records
  (bounded 30s timeout) instead of leaving partial state, and reports rollback
  failure explicitly. Take a fresh backup before a forced restore.
- **Backup scope:** documents contain etcd records under `/territory`, not
  extension package directories or the cluster CA. Preserve the control
  plane's extension store directory and its PKI directory (`ca.crt`/`ca.key`,
  server and admin certificates) separately; treat the CA private key as a
  secret, store any copy encrypted/access-controlled, and never put it in a
  shared world or backup artifact. Optional `--with-ca`/`--with-packages`
  bundling was cut from 1.2; restore packages with `trctl extension install`
  and restore the CA before starting a replacement control plane.

## Workload content

`spec.files` entries stage files/overlays (for example `server.properties`)
before the runtime's `Prepare`; `spec.content` locks plugins and mods by exact
project name/version through a content provider extension (`content.modrinth`,
`content.curseforge`, ...). The provider resolves the lock to a URL, checksum
and destination (`plugins/` for plugins, `mods/` for mods), writes the result
into the Workload's `io.github.sodinq.territory/content-resolved.<provider>`
annotation, and the workload waits (`ContentPending` warning event) until every
lock is resolved. Changing a lock changes the resolved files and rolls replicas
under the strategy; runtimes load the new files on process start (no live
reload).

The agent downloads resolved remote files into the shared artifact cache under
`<agent data-dir>/artifacts/content/` keyed by SHA-256 (or SHA-512 when that is
the provider's checksum), verifies every supplied digest and size before
staging, and prefetches all remote entries before replacing any file. A failed
download/checksum leaves previous content in place and fails the allocation
with `prepare: stage content: ...` in status/events. The agent rechecks path
safety while staging: absolute paths, `..`, `\`, `:`, NUL, duplicate
destinations and file/directory prefix collisions are rejected, and symlinked
target directories/files are refused. Inline text is bounded (256 KiB per
entry, 1 MiB total per workload). The artifact cache is content-addressed and
has no automatic GC in 1.3; remove unused digests only while no allocation on
that node may start from them, or size node data disks for your content set.

## Extension signing and strict installs

Sign a package directory with a local ed25519 key and add the printed public
key to the control plane's `extensions { trusted_keys = [...] }` list; set
`require_signature = true` to refuse unsigned or unknown-key packages at
upload/install. Multiple trusted keys allow rotation: add the new key, sign and
install packages, remove the old key. Keys can be PEM public key file paths or
`base64:` raw 32-byte values; private keys stay on the signing workstation
(`0600`, never in `cluster.hcl` or backups). `trctl extension list` shows a
`SIGNED` column (`no`, `yes`, `unverified`) and `trctl get extension -o json`
shows `spec.signed`, `spec.signerKey` and the package digest; unsigned packages
remain accepted when strict mode is off. Agents copy the signature file with
the package, while enforcement happens centrally at upload. See
[Extensions](reference/extensions.md#signing-and-trusted-keys).

## Drain and rollout

Cordoning marks a node unschedulable without touching running allocations:

```console
$ trctl cordon node node-02
$ trctl uncordon node node-02
```

Draining cordons the node, evicts every allocation bound to it and waits
until each affected Workload has its desired replicas Running and Ready on
other nodes:

```console
$ trctl drain node node-02 --timeout 2m
```

- On timeout `trctl drain` exits non-zero and names the pending Workloads
  (`ready/desired off-node`); the node stays cordoned so nothing is scheduled
  back onto it. Check node capacity, cordoned nodes and allocation events,
  then re-run `trctl drain node <name>` (safe: with no allocations left it
  reports success) or `trctl uncordon` once the node is healthy again.
- `--force` evicts allocations and returns without waiting; use only when
  replacements are not expected (for example decommissioning).
- Eviction stops the agent process gracefully; the agent snapshots its world
  before stopping, and a replacement allocation on another node restores the
  newest snapshot for that workload/ordinal before `Prepare`. A `FreshWorld`
  warning is recorded when no snapshot exists.

Rolling a replicated workload over a spec change uses the workload's
`strategy` budgets (defaults: one replica unavailable at a time, no surge):

```hcl
workload "lobby" {
  runtime  = "paper"
  replicas = 3
  server { version = "1.21.11" eula = true motd = "new" }
  strategy {
    max_unavailable   = 1
    max_surge         = 0
    min_ready_seconds = 10
  }
}
```

The controller stops old allocations only while ready replicas stay at or
above `replicas - max_unavailable`; with `max_unavailable = 0` and
`max_surge = 1` it starts a temporary surge allocation (ordinal `replicas`)
and waits for it to be Ready before stopping an old one. Replacements must
stay Ready for `min_ready_seconds`. The workload status shows the rollout as
it progresses; `trctl get allocations` lists temporary surge ordinals too.

## Rolling upgrade

`trctl upgrade` changes nothing; it reports the control plane version, whether
storage answers, and every agent's version, and warns when they differ.

1. `trctl upgrade` and read the report. `trctl backup --file pre-upgrade.json`.
2. Upgrade agents first, one at a time: install the new binary, restart the
   agent, confirm the node returns to `Ready` and `trctl upgrade` shows the new
   version for it.
3. Upgrade control-plane replicas one at a time, starting with a follower.
   For a 0.3 to 1.0 jump, follow the [migration guide](migrations/0.3-to-1.0.md).
   (check `territory_control_plane_leader` or the logs). Stop it, replace the
   binary, start it; it re-campaigns and follows. Then the leader.
4. If an extension package version changed, build and install it
   (`just extension-packages`, `trctl extension upgrade <id> --source <dir>`);
   agents pick it up on their next sync.
5. On a 1.0 control plane, run `trctl upgrade --api-version v1` to rewrite any
   pre-1.0 records to the canonical stored version; it is idempotent and
   reports per-kind counts. 1.1 served only v1 and removed that migration, so
   finish it before upgrading a 0.3 cluster past 1.0.
6. `trctl upgrade` should show every agent and the control plane on the same
   version.

Rolling back is the same procedure with the previous binary; extension
rollback is `trctl extension install <id> --source <older-version>` (the older
version directory is kept).

## Alerts

`examples/observability/alerts.yml` holds the Prometheus rules; every alert
names its section below in `runbook_url`.

### No leader

`TerritoryNoLeader` — `territory_control_plane_leader` does not sum to 1 for
2 minutes (or no replica is scraped). Controllers and control-plane extensions
are not running.

1. Check the control-plane processes and their logs for `leader election
   failed` or etcd errors.
2. Check etcd (`territory_storage_up`, `trctl get nodes` via any replica).
3. With several replicas: is one partition unable to reach etcd? Restart the
   replica whose session is stuck; the others campaign automatically.

### Node not ready

`TerritoryNodeNotReady` — `territory_node_ready{node=...}` is 0 for 5 minutes.

1. `trctl get node <name> -o json` — `status.conditions` says why
   (`NoHeartbeat`, `LeaseExpired`, `Deleting`).
2. On the machine: is `territory-agent` running? `journalctl -u
   territory-agent`. Does it reach any of its `--control-plane` endpoints?
3. Certificate expired or wrong node name: re-join with `trctl reset node
   <name>` and `trctl join`.
4. Allocations on a lost node are marked `NodeLost` and re-created by the
   workload controller when another node has room.

### Reconcile errors

`TerritoryReconcileErrors` — one reconciler's error rate exceeds 0.2/s for
10 minutes.

1. Find the reconciler in the alert label (`node`, `workload`, `allocation`,
   `resourcedefinition`) and grep its log lines: the control plane logs
   `reconcile failed` with the request and error.
2. `storage: revision conflict` once in a while is a retried race; sustained
   errors usually mean validation refused an object (the message names the
   field) or etcd is failing (`TerritoryStorageUnavailable`).
3. Fix the offending object (`trctl get <kind> <name> -o json`, correct the
   field, `trctl apply -f`), or the storage, and the rate falls back to zero.

### Storage unavailable

`TerritoryStorageUnavailable` — `territory_storage_up` is 0 for 2 minutes;
`/readyz` answers 503 and writes fail.

1. Check etcd: `etcdctl endpoint health` against each endpoint, and the
   `storage.etcd_endpoints` list on the control plane.
2. Check certificates if the store uses TLS (`storage.ca_cert`/`cert`/`key`).
3. Restore quorum: bring back lost etcd members before restarting control
   planes; a minority side cannot write and its lease expires, so the
   majority side keeps or takes leadership.

### Audit retention and drops

`TerritoryAuditDropped` - one or more audit records were dropped in the last
5 minutes.

1. Check the control-plane log for `audit record dropped` and its `reason`
   (`audit queue is full` or a write error).
2. A full queue during a write burst: lower the mutation rate or check etcd
   latency (`TerritoryStorageUnavailable`). Audit records are kept for
   `audit.retention` (default `168h`; `0s` disables pruning and grows etcd).
3. A dropped record is not retried; the counter stays increased until the
   window rolls off.

### Rate limiting

`TerritoryRateLimited` - more than one 429 per second for 10 minutes on the
`api` or `join` bucket.

1. Find the caller in the API server log or inspect recent identities; the
   response carries `Retry-After`.
2. For `/bootstrap/join` keyed by source address, check for a retry loop or
   a NAT reusing one address.
3. Raise `server.rate_limit.requests_per_second`/`burst` (or the `join_*`
   values) if the traffic is legitimate, or stop the abusive client.

### API errors

`TerritoryAPIErrors` — more than 0.5 5xx responses per second for 10 minutes.

1. Look at `territory_apiserver_requests_total{code=~"5.."}` by `pattern` to
   find the endpoint, then at the control plane log around those requests
   (`encode response`, `storage failure`).
2. Storage faults usually show up as `TerritoryStorageUnavailable` first;
   a failed restore write rolls back to the pre-restore records and reports a
   rollback failure explicitly; if both fail, restore from the latest backup.
