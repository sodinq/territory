# Cluster configuration reference

`cluster.hcl` configures the control plane and agent defaults. Every block and
field is optional unless marked otherwise; the defaults describe a
single-machine development cluster.

```
cluster "<name>" {
  api_version     = "..."
  control_plane   { ... }
  storage         { ... }
  server          { ... }
  agent           { ... }
  extensions      { ... }
  defaults        { ... }
  audit           { ... }
}
```

The `cluster` block label (`<name>`) is required.

## `cluster`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `api_version` | string | — | Configuration schema version, e.g. `"io.github.sodinq.territory/v1"`. Recorded, not enforced. |

## `control_plane`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `endpoints` | list(string) | — | Addresses clients and agents use, e.g. `["cp1:9443"]`. The first is the bootstrap address. |
| `leader_election` | bool | `true` | etcd-backed single-writer election: controllers, scheduler work and the control-plane extension supervisor run only on the leader replica; the API and agent services run on every replica. `false` skips the election for a deliberately unprotected single control plane; a store without election (in-memory `--dev`) always leads. |

## `storage`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `etcd_endpoints` | list(string) | `["127.0.0.1:2379"]` at the CLI | etcd members. One is a single-node cluster; three or five give quorum. |
| `embedded` | bool | `false` | Let territory manage a single-node etcd. Do not combine with an external cluster. |
| `data_dir` | string | `/var/lib/territory/etcd` | etcd data directory in embedded mode. |
| `ca_cert` | string | — | CA that signed the etcd server certificate. |
| `cert` | string | — | Client certificate for etcd. |
| `key` | string | — | Client private key for etcd. |

Setting none of `ca_cert`/`cert`/`key` connects to etcd without TLS.

## `server`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `listen` | string | `:9443` | API server bind address. |
| `tls_cert` | string | — | Serving certificate. Required unless the listener is loopback-only. |
| `tls_key` | string | — | Serving private key. |
| `client_ca` | string | — | When set, the listener requires a client certificate signed by this CA. |
| `read_header_timeout_seconds` | number | `10` | Header read timeout. |
| `rate_limit.requests_per_second` | number | disabled | Per-identity token refill rate for API requests. Present only inside `server { rate_limit { ... } }`. |
| `rate_limit.burst` | number | - | Per-identity bucket size. Required with `requests_per_second`; both must be greater than zero. |
| `rate_limit.join_requests_per_second` | number | API rate | Separate bucket for `/bootstrap/join`, keyed by source address. |
| `rate_limit.join_burst` | number | API burst | Burst for the join bucket. |

## `worlds`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dir` | string | `/var/lib/territory/worlds` (dev: temp dir) | World snapshot archive directory, content-addressed by SHA-256. With several control-plane replicas it must be shared storage visible to all of them. If agents also mount it (agent `--worlds-dir`), they use direct mode: blobs go to the shared directory and only metadata crosses gRPC, avoiding control-plane transfer for multi-GB worlds; otherwise agents relay chunks (1 MiB, default `tar`) through the control plane. |
| `keep` | number | `3` | Snapshots kept per Workload and ordinal; the leader prunes older `WorldSnapshot` records and deletes payload blobs no remaining snapshot references. `0` disables pruning. |

## `audit`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `retention` | duration | `168h` | How long `AuditRecord` objects are kept before the retention controller prunes them. `0s` disables pruning. |

## `agent`

Node defaults, applied by `trctl join` and by a bare `territory-agent`.

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `data_dir` | string | `/var/lib/territory` | Node data root: workloads, artifacts, runtimes. |
| `address` | string | detected non-loopback | Node advertise address (IP or DNS name, no port) other nodes use to reach allocations; an explicit loopback address is allowed only for single-host clusters. The agent flag `--address` overrides detection. |
| `worlds_dir` | string | - | Shared world-store directory mounted on the node; when set, agents write/read snapshot blobs directly there (direct mode) instead of relaying archives through the control plane. Must be the same shared store as the control plane's `worlds.dir`. |
| `labels` | map(string) | — | Labels stamped onto the node; these drive scheduling. |
| `heartbeat_interval_seconds` | number | `10` | Lease renewal interval. |
| `lease_duration_seconds` | number | `40` | Silence tolerated before the node is marked `NotReady`. Must be at least 3× the heartbeat. |
| `cpu` | string | detected cores | Advertised CPU capacity. |
| `memory` | string | unknown | Advertised memory capacity. |
| `max_workloads` | number | `0` | Replica cap per node regardless of resources. `0` means unlimited. |

The agent discovers installed JDKs by running `java -version` on candidates from
`JAVA_HOME`, every `PATH` directory, `/usr/lib/jvm` (Unix), macOS
`/Library/Java/JavaVirtualMachines`, and common Windows JDK vendor folders
under Program Files/Local Programs; `Node.status.agent.javaVersions` reports the
sorted distinct major versions. Runtime preparation prefers the exact requested
major and falls back to the highest newer major.

## `extensions`

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dir` | string | `/var/lib/territory/extensions` | Where uploaded extension packages are installed, one directory per extension and version. `territory-server --extensions-dir` overrides it; `--dev` defaults to a temporary directory. |
| `run_as` | string | current user | Linux/Unix only: unprivileged user for control-plane extension processes; the host creates or resolves it, gives it package/socket directories, launches with that credential and restricts sockets to `0600`. An unknown uncreatable user or unwritable directory fails startup. On Windows setting it is refused with an actionable error. |
| `require_signature` | bool | `false` | Refuse uploads/installs of unsigned packages or signatures not matching `trusted_keys`. Requires at least one `trusted_keys` entry. |
| `trusted_keys` | list(string) | - | Ed25519 public keys for package signature verification: a path to a PEM `PUBLIC KEY` or base64 raw-key file, or `base64:<raw 32-byte key>` inline. Multiple keys allow rotation; remove the old key after re-signing/re-installing. |

## `defaults`

Workload defaults. A workload that omits a field inherits from here.

| Field | Type | Meaning |
| --- | --- | --- |
| `java_version` | string | Default Java major version. |
| `minecraft_version` | string | Default server version. |
| `memory` | string | Default heap size. |
| `cpu` | string | Default CPU request. |

## Load-time validation

Loading fails when:

| Condition | Message mentions |
| --- | --- |
| The `cluster` block has no label | `cluster name` |
| `storage.embedded` is true with no `etcd_endpoints` | `etcd_endpoints` |
| `server.listen` is not loopback and has no `tls_cert`/`tls_key` | `tls_cert` |
| `lease_duration_seconds < 3 × heartbeat_interval_seconds` | `lease_duration_seconds` |

Plaintext HTTP is additionally refused at startup unless the listener is a
loopback address.

## Paths used by the build

| Path | Contents |
| --- | --- |
| `/etc/territory/pki` | Cluster CA, server and client certificates (created by `trctl init`; not implemented yet). |
| `/var/lib/territory/etcd` | etcd data in embedded mode. |
| `/var/lib/territory/workloads/<allocation>` | One replica's world, configuration and logs. |
| `/var/lib/territory/artifacts` | Downloaded server jars, shared by all replicas. |
| `/var/lib/territory/runtimes` | Installed runtime versions. |
