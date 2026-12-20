# CLI reference

```
trctl [global flags] <command> [arguments]
```

`trctl` is an API client. It never reads a cluster's files and never talks to
etcd; if a request fails, the cause is the control plane or the connection.

## Global flags

| Flag | Environment variable | Default | Meaning |
| --- | --- | --- | --- |
| `--server <url>` | `TERRITORY_SERVER` | `https://127.0.0.1:9443` | API server endpoint. A bare `host:port` is treated as `https://`. Use an explicit `http://` for plaintext dev servers. |
| `--ca <path>` | `TERRITORY_CA` | — | CA bundle used to verify the server certificate. |
| `--cert <path>` | `TERRITORY_CERT` | — | Client certificate for mTLS. |
| `--key <path>` | `TERRITORY_KEY` | — | Client private key. |
| `--insecure` | — | `false` | Skip certificate verification and allow plaintext HTTP. Dev only. |
| `--timeout <duration>` | — | `30s` | Per-request timeout. Watches are exempt. |
| `-o, --output <format>` | — | `table` | `table`, `wide`, `json`, `name`. |
| `--version` | — | — | Print the client version. |

`--version` is also a command (`trctl version`), which additionally prints the
server's version when it is reachable.

## Kinds

Commands that take a kind accept the plural, the singular, or a short name:

| Kind | Plural | Singular | Short names |
| --- | --- | --- | --- |
| Node | `nodes` | `node` | `no` |
| Workload | `workloads` | `workload` | `wl` |
| Allocation | `allocations` | `allocation` | `alloc` |
| Extension | `extensions` | `extension` | `ext` |
| BootstrapToken | `bootstraptokens` | `bootstraptoken` | `bt` |
| ResourceDefinition | `resourcedefinitions` | `resourcedefinition` | `rd` |
| Event | `events` | `event` | `ev` |

Kinds a `ResourceDefinition` established resolve by the same names (kind,
plural, singular, short name) through the server's discovery, so `trctl` does
not need to know them in advance.

## `trctl get`

```
trctl get <kind> [name] [-l <selector>]
```

Lists a kind, or prints one object.

| Flag | Default | Meaning |
| --- | --- | --- |
| `-l, --selector <expr>` | — | Label filter, `key=value` pairs separated by commas. List only. |
| `--for <Kind/Name>` | — | Events about this object, e.g. `--for Workload/survival`. Events only. |

Events come back newest first; repeats of the same cause on the same object are
one row with a count.

Output formats:

| `-o` | Result |
| --- | --- |
| `table` | Kind-specific columns (below). |
| `wide` | Same columns; reserved for extra ones. |
| `json` | The API's JSON response, indented. |
| `name` | `<plural>/<name>` per object, one per line. |

Table columns by kind:

| Kind | Columns |
| --- | --- |
| Node | `NAME STATUS AGENT CPU MEMORY AGE` |
| Workload | `NAME PHASE READY RUNTIME VERSION AGE` |
| Allocation | `NAME WORKLOAD NODE PHASE ORDINAL PID AGE` |
| Extension | `NAME VERSION PLATFORM PHASE AGE` |
| BootstrapToken | `NAME USES EXPIRES REVOKED AGE` |
| ResourceDefinition | `NAME KIND GROUP SCOPE PHASE` |
| Event | `LAST SEEN TYPE REASON OBJECT MESSAGE COUNT` |
| Role | `NAME RULES AGE` |
| AuditRecord (`audit`) | `TIME USER VERB KIND NAME OUTCOME CODE SOURCE` |
| WorldSnapshot (`worldsnapshots`) | `NAME WORKLOAD ORDINAL SIZE FORMAT SOURCE REASON AGE` |

`READY` is `readyReplicas/replicas`. `CPU` and `MEMORY` are the node's
allocated total, in cores and GiB. A missing value prints `-`.

## `trctl world`

```
trctl world list
trctl world export <snapshot> --file <path>
trctl world import [<workload> <archive>] --file <path> --workload <name> [--ordinal <n>] [--format tar] [--reason import]
trctl world snapshot <workload> [--ordinal <n>] [--timeout 10m]
trctl world restore <snapshot> [--timeout 10m]
```

`world list` (alias `world ls`) prints the same rows as
`trctl get worldsnapshots`: `NAME WORKLOAD ORDINAL SIZE FORMAT SOURCE REASON
AGE`.

`world export` streams one snapshot archive to a local file (atomic temp+rename,
0600, no 30s request timeout so multi-GB snapshots stream through) through the
cluster-admin-only endpoint `GET /apis/io.github.sodinq.territory/v1/worldsnapshots/{name}/archive`.
`world import` accepts either `<workload> <archive>` positionally or `--workload`/`--file`; it hashes the local file, streams it to the cluster-admin-only `POST .../worldsnapshots/archive` endpoint with `X-Snapshot-Sha256`/`X-Snapshot-Size`, verifies digest/size server-side and records `WorldSnapshot` metadata (deduplicates existing blobs). `world snapshot` stops the allocation gracefully so its agent archives and uploads the
world, then waits for the new `WorldSnapshot`; the controller replaces the stopped
replica so the server comes back on the fresh snapshot. `world restore` annotates the
workload with the chosen snapshot and ordinal; the controller stops and recreates
that replica with the restore annotations, the agent purges the old local world and
restores the exact snapshot before `Prepare`, and the command waits for the replica
to report Ready. Both waiters honour `--timeout`.

## `trctl describe`

```
trctl describe <kind> <name>
```

Prints metadata, conditions, spec and status. `uid`, `created`, `revision`,
`generation`, `labels`, owner references and deletion time are shown when
present.

## `trctl apply`

```
trctl apply -f <file> [-f <file>...]
```

Creates or updates objects from manifests. Repeatable.

| Flag | Default | Meaning |
| --- | --- | --- |
| `-f, --filename <path>` | — | Manifest file. `.hcl` for workloads, `.json` for captured API objects. Required at least once. |

Behaviour:

| Situation | Result |
| --- | --- |
| Object absent | `POST`, prints `<plural>/<name> created`. |
| Object present, no `metadata.resourceVersion` in the file | Reads the object, adopts its revision, `PUT`, prints `configured`. |
| Object present, revision in the file matches storage | `PUT`, prints `configured`. |
| Object present, revision in the file is stale | Fails with 409; nothing is written. |
| File extension is neither `.hcl` nor `.json` | Fails with `unsupported manifest type`. |

An HCL file may contain several `workload` blocks.

## `trctl delete`

```
trctl delete <kind> <name>
```

Reads the object, then deletes it with its revision as a precondition, so a
concurrent change is reported instead of overwritten. Prints
`<singular> "<name>" deleted`.

## `trctl logs`

```
trctl logs <workload> [-f] [--tail <n>] [--allocation <name>]
```

Prints a workload's server output, resolving its lowest-ordinal allocation
unless `--allocation` names one.

| Flag | Default | Meaning |
| --- | --- | --- |
| `-f, --follow` | `false` | Keep streaming new output. |
| `--tail <n>` | `200` | Lines of history to print first. `0` means the whole buffer. |
| `--allocation <name>` | — | Read this allocation instead of resolving the workload. |

The history is the control plane's buffer (256 KiB per allocation, the newest
lines kept), fed by the agent as the server writes. A server that has produced
no output yet, or an allocation that has never reached an agent, prints
nothing. Output stops if the follower falls more than 64 chunks behind; run the
command again to catch up.

## `trctl version`

```
trctl version
```

Prints the client build, then the server's:

```console
$ trctl version
client: v0.1.0-dev (commit unknown, built 2026-12-14T13:02:12Z, go1.27.4, windows/amd64)
server: v0.1.0-dev (commit unknown, go1.27.4, windows/amd64)
```

If the server is unreachable, the client line is still printed and the server
line says why.

## `trctl token`

```
trctl token create [--ttl <duration>] [--node-name <name>] [--role <name>] [--labels k=v,...] [--usage join-agent]
trctl token list
trctl token revoke <name>
```

`create` prints the token to stdout, once. Only its SHA-256 is stored, so
`token list` shows metadata but never the secret.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--ttl <duration>` | `24h` | How long the token stays valid. `0` never expires. |
| `--node-name <name>` | — | Bind the token to one node, which also makes it single-use. |
| `--labels k=v,...` | — | Labels to stamp on the joining node. |
| `--usage <usage>` | `join-agent` | `join-agent` or `join-control-plane`. |
| `--role <name>` | - | Attach the existing custom `Role` to the joining certificate as organization `territory:role:<name>`. The role must already exist; it is validated at join time too. |

A token without `--node-name` is multi-use until it expires, like a kubeadm
bootstrap token. Pin one to a node when it should not be.

## `trctl extension`

```
trctl extension install <id> --source <dir>
trctl extension upgrade <id> --source <dir>
trctl extension sign <dir> --key <private-key.pem>
trctl extension list
trctl extension uninstall <id>
```

`--source` is a package directory holding `extension.hcl` and every file it
names; files may live in subdirectories (portable relative slash paths, no
hidden/`..`/backslash/colon components). The manifest `id` must equal `<id>`.
The package is uploaded to the control plane, which installs it under its
extensions directory and creates or updates the `Extension` object. `sign`
computes the package digest and writes `extension.sig` (ed25519 over
`territory-extension-v1\n<digest>`), creating the PEM private key if missing
and printing the public key for `extensions.trusted_keys`. `extension list`
shows a `SIGNED` column: `no`, `yes` (verified against a trusted key), or
`unverified` (signed but no trusted key matched in non-strict mode):

| Command | Result |
| --- | --- |
| `install` | Creates the Extension object and records `Installed`; re-installing the same version with the same entrypoint is a no-op. |
| `upgrade` | Requires an installed extension and a version other than the current one; records the new version and keeps the previous version directory for rollback. |
| `list` | Same as `trctl get extensions`; honours `-o`. |
| `uninstall` | Deletes the Extension object and its package files; refused while a workload or a ResourceDefinition still uses the extension, naming what does. |

## `trctl reset`

```
trctl reset node <name> [--force]
```

Removes one Node object, its lease and the allocations bound to it; other
nodes and their allocations are untouched. Without `--force` it is refused
while the node has active allocations (any phase other than `Succeeded` or
`Failed`), naming them; with `--force` those allocations are deleted first,
which tells the agent to stop their processes. Certificates stay on the
machine: stop the agent, delete its data directory or run `trctl join` again,
then start it to re-join.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--force` | `false` | Delete active allocations bound to the node instead of refusing. |

## `trctl cordon`, `uncordon` and `drain`

```
trctl cordon [node] <name>
trctl uncordon [node] <name>
trctl drain [node] <name> [--timeout <duration>] [--force]
```

`cordon` sets `spec.unschedulable = true` on the Node so the scheduler places
no new replicas there; running allocations stay up. `uncordon` clears it.
Both are idempotent and report when the node was already in that state.

`drain` cordons the node, deletes every Allocation bound to it (the agent
stops the process and removes its work directory), then waits until each
affected Workload has its desired replicas Running and Ready on other nodes.
The node stays cordoned; run `trctl uncordon node <name>` after maintenance.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--timeout <duration>` | `2m` | How long to wait for replacements before reporting pending Workloads and exiting non-zero. The node stays cordoned. |
| `--force` | `false` | Evict the node's allocations and return without waiting for replacements. |

`drain` is safe to rerun: once the node has no allocations it reports success.
It stops each allocation gracefully; the agent snapshots its world and the
replacement restores the latest snapshot for that workload/ordinal. A drained
survival server thus keeps its world when a snapshot exists and records a
`FreshWorld` warning when none does.

## `trctl backup` and `trctl restore`

```
trctl backup --file <path>
trctl restore --file <path> [--force] [--dry-run]
```

`backup` writes every record under `/territory` to a JSON document (format
version 1: `formatVersion`, `createdAt`, `recordCount`, and `records` entries
of `{key, data}`). The file is written to a temporary name and renamed,
and is created 0600. Only cluster-admin certificates may back up or restore.
`restore` refuses a cluster that already holds records unless `--force` is
given, in which case existing records are deleted first. The whole document is
validated before deleting anything, and a failed write rolls back to the
pre-restore records (the error reports if rollback itself fails); take a fresh
backup before forcing a restore. Extension package directories and the cluster
CA are not part of the document: preserve them separately (keep the CA private
key secret), re-install extensions with `trctl extension install`, and restore
the CA before starting a replacement control plane.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--file, -f <path>` | - (required) | Backup file to write (`backup`) or read (`restore`). |
| `--force` | `false` | `restore` only: replace the cluster's records even when it is not empty. |
| `--dry-run` | `false` | `restore` only: validate the document and report record counts, whether the cluster is non-empty and whether `--force` would be required; writes nothing. |

## `trctl join`

```
trctl join <endpoint> --token <token> --data-dir <path> [--node-name <name>] [--labels k=v,...] [--region <r>] [--zone <z>] [--address <host>]
```

Redeems the token at `<endpoint>/bootstrap/join`, writes `ca.crt`, `agent.crt`
and `agent.key` under `<data-dir>/pki`, and prints the agent command to run.
With `--unit-dir` (e.g. `/etc/systemd/system`) it writes
`territory-agent.service` instead and prints the two `systemctl` commands to
enable it.

The join endpoint authenticates with the token only: a node has no certificate
yet. Everything else on the API requires one.

With `--check` every precondition is reported (`ok`/`FAIL` lines) and nothing
is redeemed or written: token shape (`id.secret`), data directory, node name,
labels, an optional `--address` host, unit directory and whether the control
plane answers `/version` with the configured CA. The command exits non-zero
when any check failed.

`--address` is the routable host or IP the node advertises to other nodes for
allocation endpoints; the printed agent command and unit file include it.

## `territory-agent`

Not part of `trctl`; shipped as its own binary.

```
territory-agent --control-plane <endpoint>[,<endpoint>...] [--cert <path>] [--key <path>] [--ca <path>] [--data-dir <path>]
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--control-plane` | - (required) | Agent service gRPC endpoint(s), e.g. `cp1:9444`; comma-separated replicas are tried in turn on every reconnect. |
| `--cert`, `--key` | `/etc/territory/pki/agent.crt`, `.key` | Node certificate from `trctl join`. |
| `--ca` | `/etc/territory/pki/ca.crt` | CA bundle used to verify the control plane. |
| `--data-dir` | `/var/lib/territory` | Workload directories, artifacts, runtimes. |
| `--extensions-dir` | `<data-dir>/extensions` | Installed runtime extension packages, laid out as `<id>/<version>/`. |
| `--extension-run-as` | current user | Linux/Unix only: run runtime extension processes as this unprivileged user; unknown/uncreatable users and unowned directories fail startup with an actionable message. |
| `--api-server` | derived from `--control-plane` (`:9443`) | Control-plane HTTP API endpoint(s) for listing and downloading extension packages, comma-separated for failover (env `TERRITORY_SERVER`). |
| `--node-name` | hostname | Must match the certificate's `system:node:<name>` identity. |
| `--labels k=v,...` | — | Node labels; the scheduler uses them. |
| `--address` | detected non-loopback | Advertised node address (IP or host, no port) other nodes use to reach allocations. Empty auto-detects a non-loopback interface address; explicit `127.0.0.1` is only for single-host clusters. Env `TERRITORY_ADDRESS`. |
| `--worlds-dir` | - | Shared world-store mount for direct snapshot upload/download (env `TERRITORY_WORLDS_DIR`); same shared store as `worlds.dir`. Empty relays through the control plane. |
| `--cpu`, `--memory` | detected / unknown | Advertised capacity. |
| `--heartbeat-interval`, `--lease-duration` | `10s`, `40s` | Lease renewal and expiry. |
| `--insecure` | `false` | Plaintext gRPC to the control plane. Dev only. |

The agent reconnects with jittered backoff (1s doubling to 60s) and re-registers
on every reconnect.

## `trctl init`

```
trctl init [--pki-dir <dir>] [--cluster-name <name>] [--endpoint host:port]... [--force]
```

Writes the cluster's identity material into `--pki-dir`:

| File | Mode | Contents |
| --- | --- | --- |
| `ca.crt`, `ca.key` | 0644, 0600 | Cluster CA, valid 10 years. |
| `server.crt`, `server.key` | 0644, 0600 | Serving certificate for the API and agent endpoints, valid 1 year. SANs include `localhost`, `127.0.0.1` and every `--endpoint` host. |
| `admin.crt`, `admin.key` | 0644, 0600 | Client certificate CN `system:admin`, group `system:masters`, valid 90 days. |

Refuses to overwrite an existing CA unless `--force` is given. Prints the
`territory-server` command to start the control plane and the `trctl token
create` command to mint the first join token. With `--unit-dir` it also writes
`territory-server.service` pointing at the generated certificates. It starts
nothing: etcd, the server and the controllers are separate steps.

A failure part way removes what the run created (only files that did not
exist before, or the whole directory when init made it), so no partial PKI is
left behind. `--check` reports cluster name, PKI directory, existing CA /
`--force`, endpoint `host:port` format and the unit directory without writing
anything.

## `trctl upgrade`

```
trctl upgrade
```

Prints the control plane version, storage reachability (`/readyz`) and every
agent's version grouped by node, and warns when any agent differs from the
control plane. It changes nothing: a rolling upgrade is a manual stop and
restart with the new binary — agents first, then control-plane replicas one at
a time, after `trctl backup`.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success. |
| 1 | The request failed: API error, connection error, invalid manifest. |
| 2 | Usage error: unknown flag, wrong number of arguments, unknown kind. |

Errors print to stderr prefixed with `Error:`. API errors include the HTTP
status and the API's reason, for example:

```
Error: api error (409 Conflict): metadata.resourceVersion is required for updates; read the object and retry
```
