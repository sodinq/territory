# HTTP API reference

Base path: `/apis/<group>/<version>`. Built-in kinds are served under
`/apis/io.github.sodinq.territory/v1`. A kind a `ResourceDefinition`
established is served under its own group and version ([Kinds defined at
runtime](kinds.md)). 1.1 serves only this version; the deprecated `v1alpha1`
view, its routes and conversion package were removed in 1.1.
Transport: HTTPS with JSON bodies, `Content-Type: application/json`. Request
bodies are capped at 4 MiB.

## Service endpoints

| Method | Path | Response |
| --- | --- | --- |
| `GET` | `/healthz` | `{"status":"ok","uptimeSeconds":N}`; liveness only. |
| `GET` | `/readyz` | `{"status":"ok"}`, or `503 StorageUnavailable` when etcd is unreachable. |
| `GET` | `/version` | Build identity: `major`, `minor`, `gitVersion`, `gitCommit`, `buildDate`, `goVersion`, `platform`. |
| `GET` | `/metrics` | Prometheus text format. |
| `GET` | `/backup` | Export every record under `/territory` as a backup document. Cluster-admin only. |
| `POST` | `/backup/restore` | Replace the cluster's records with a backup document; `?force=true` required when not empty. Cluster-admin only. |
| `GET` | `/apis/io.github.sodinq.territory/v1/worldsnapshots/{name}/archive` | Stream one snapshot archive (`application/x-tar`, `Content-Length`, attachment filename). Cluster-admin only (`backup` verb). |
| `POST` | `/apis/io.github.sodinq.territory/v1/worldsnapshots/archive` | Import an archive stream with `X-Snapshot-Sha256`/`X-Snapshot-Size` and `workload`, `ordinal`, optional `format`/`reason`; verifies digest/size, dedupes blobs, creates metadata. Cluster-admin only (`restore` verb). |
| `GET` | `/apis` | API group list, including groups from `ResourceDefinition` objects. |
| `GET` | `/apis/<group>` | One API group. |
| `GET` | `/apis/<group>/<version>` | `APIResourceList`: every kind in that group and version, plus `<plural>/status`. |

## Bootstrap

| Method | Path | Auth |
| --- | --- | --- |
| `POST` | `/bootstrap/join` | The bootstrap token in the body, nothing else. |

Request:

```json
{"token": "lqo7b2.pkropasttmjqzy5h", "nodeName": "node-01", "labels": {"region": "cn"}, "region": "cn", "zone": "a"}
```

Response `201`:

```json
{"nodeName": "node-01", "caCert": "-----BEGIN CERTIFICATE-----", "certificate": "-----BEGIN CERTIFICATE-----", "key": "-----BEGIN EC PRIVATE KEY-----"}
```

The control plane creates or updates the `Node`, stamps the token's labels,
increments `status.uses` on the `BootstrapToken`, and issues a client
certificate with CN `system:node:<nodeName>` in group `system:nodes`.

Failures: `401` for unknown, expired, revoked, wrong-usage or wrong-node tokens;
`422` for a missing or invalid `nodeName`; `503` when the server has no cluster
CA configured.

## Backup and restore

`GET /backup` returns a backup document:

```json
{
  "formatVersion": 1,
  "createdAt": "2026-12-17T10:00:00Z",
  "recordCount": 2,
  "records": [
    {"key": "/territory/workloads/survival", "data": {"apiVersion": "io.github.sodinq.territory/v1", "kind": "Workload"}}
  ]
}
```

`data` is the stored JSON document embedded as JSON. `POST /backup/restore`
takes the same document:

| Response | Meaning |
| --- | --- |
| `200` | `{"restored": N}`; records written in document order. |
| `409 Conflict` | The cluster holds records and `force` was not set; the message names the count. |
| `422 Invalid` | Not a backup document, unsupported `formatVersion`, a key outside `/territory`, duplicate keys, or non-JSON data. |
| `501 BackupUnsupported` | The storage backend cannot dump or restore records. |

With `?force=true` existing records are deleted before writing; a failure part
way leaves a partial restore. Only `system:masters` certificates hold the
`backup` and `restore` verbs. Extension package directories are not in the
document; re-install extensions after restoring onto a new control plane.

## API versions

| Version | Status | Notes |
| --- | --- | --- |
| `io.github.sodinq.territory/v1` | Current and only served version | Frozen 1.0 shape; records are always stored with this `apiVersion`. |

`GET /apis` names `v1` in `preferredVersion`. The deprecated `v1alpha1` view,
conversion package and `/upgrade/migrate` endpoint were removed in 1.1, as
scheduled in 1.0; a 0.3 cluster migrates its records with a 1.0 control plane
before upgrading to 1.1. `trctl upgrade --api-version v1` on 1.1 returns that
guidance instead of migrating.

**Deprecation and change policy.** The `v1` JSON shape is frozen: fields are
only added, optional and omitted when unset, never renamed or removed; a new
request field is refused by older servers (unknown fields are rejected with
`422`), and new response fields are ignored by older clients. Golden snapshots
in `api/v1/testdata/golden/` make any tag, name or omission change fail
`just verify`. A breaking change needs a new API major version with conversion
and a one-minor compatibility window (planned only for a future 2.0).
Compatibility between control planes, agents and extensions is one minor
release, enforced at `Register`/`Describe` and described in
[compatibility](../explanation/compatibility.md).

## Audit records and rate limiting

Every mutating request (create, update, status, delete, restore, join,
extension package install, migrate) queues one `AuditRecord` under
`/territory/audit/<unixnano>-<random>`. Agent-driven allocation status writes
are audited the same way with user `system:node:<name>`. The write path is
buffered; drops are logged and counted by
`territory_apiserver_audit_dropped_total`.

| Method | Path | Meaning |
| --- | --- | --- |
| `GET` | `/apis/io.github.sodinq.territory/v1/audit` | Query audit records; cluster-admin only. |
| `GET` | `/apis/io.github.sodinq.territory/v1/audit/{name}` | One record; cluster-admin only. |

Filters: `user=<name>` (exact), `kind=<Kind>` (exact), `since=<duration|RFC3339>`
(e.g. `1h` or `2026-12-18T12:00:00Z`). Creating, updating or deleting audit
records over HTTP is refused with `405 MethodNotAllowed`; they are append-only
and pruned by the retention controller (`audit.retention`, default `168h`).

With `server.rate_limit` configured, each identity (certificate common name,
or source address for anonymous callers) has a token bucket; `/bootstrap/join`
has a separate bucket keyed by source address. Rejections are `429
TooManyRequests` with `Retry-After` (seconds) and increment
`territory_apiserver_rate_limited_total{endpoint="api"|"join"}`.

## Authorisation

Certificates carry the identity: the CN names the caller, the organizations name
its groups.

| Group | Role | May |
| --- | --- | --- |
| `system:masters` | cluster-admin | everything |
| `territory:operators` | operator | read everything; write workloads, allocations, nodes (not tokens) |
| `territory:viewers` | viewer | read everything |
| `system:nodes` | agent | read its own node, write its own node status. Allocations reach an agent over the gRPC session, not HTTP. |

Anything else is `403`. Requests without a certificate are `system:anonymous`
and have no role, which is how the server refuses unauthenticated traffic
without needing the TLS handshake to fail (the join endpoint has to stay
reachable).

## Resource endpoints

Paths below are relative to `/apis/<group>/<version>`.

| Method | Path | Meaning |
| --- | --- | --- |
| `GET` | `/{plural}` | List. |
| `GET` | `/{plural}?watch=true` | Stream events. |
| `POST` | `/{plural}` | Create. Returns `201`. |
| `GET` | `/{plural}/{name}` | Read. |
| `PUT` | `/{plural}/{name}` | Replace spec and metadata. |
| `DELETE` | `/{plural}/{name}` | Delete. |
| `GET` | `/{plural}/{name}/status` | Read the status subresource (same body as the full object). |
| `PUT` | `/{plural}/{name}/status` | Write the status subresource. |
| `GET` | `/allocations/{name}/logs` | Server output as plain text (`?tail=N`, `&follow=true`). |

`{plural}` is one of `nodes`, `workloads`, `allocations`, `extensions`,
`bootstraptokens`, `resourcedefinitions`, `events`, or a kind a
`ResourceDefinition` established in that group and version.

Unrecognised fields in a request body are rejected with `422`. An instance
whose spec violates its kind's JSON Schema is rejected with `422 Invalid` and a
message naming the failing field, e.g. `spec.members: got string, want array`.

## Extension packages

| Method | Path | Meaning |
| --- | --- | --- |
| `POST` | `/apis/io.github.sodinq.territory/v1/extensions/{name}/package` | Install or upgrade one version of an extension. |
| `GET` | `/apis/io.github.sodinq.territory/v1/extensions/{name}/package` | Download an installed version; `?version=` picks one, default is the Extension object's `spec.version`. |

Request for `POST`: `multipart/form-data` with a `manifest` form field
holding `extension.hcl`, an optional `signature` form field (base64 ed25519
over the package digest), followed by one file part per package file. Each
file part carries its portable relative path in `X-Territory-Path` (the
multipart filename falls back to the base name for legacy flat packages).
Paths may contain subdirectories, are rejected if absolute/hidden/`..`/empty/
backslash/colon/NUL, and the package is capped at 64 MiB.

The `GET` response is `200` with the same multipart layout: a `manifest` part,
a `signature` part when present, and one part per file with `X-Territory-Path`,
byte-for-byte what was uploaded. With `extensions.require_signature = true`,
unsigned uploads and signatures not matching `extensions.trusted_keys` are
rejected with `422`; successful installs record `spec.signed`, `spec.signerKey`
when verified, and the package digest in `spec.checksum`.

| Response | Meaning |
| --- | --- |
| `201` | Extension object created, phase `Installed`. |
| `200` | Existing Extension object updated: a new version, or a re-install of a version already present. |
| `409 AlreadyExists` | The version already exists with a different package digest or signature. |
| `422 Invalid` | Manifest invalid, manifest id not matching `{name}`, manifest part missing or sent late, unsafe file name/path, entrypoint file missing, unsigned package or untrusted signature in strict mode, malformed signature. |
| `404 NotFound` | No extension directory is configured on this control plane, the extension is not installed, or the requested version is not on disk. |

Node certificates (`system:nodes`) may list extensions and download packages;
installing, upgrading and deleting remain cluster-admin work.

Deleting an `Extension` removes its package directory. The delete answers
`409 Conflict` while a `Workload` (by `spec.runtime` or `spec.extensions`) or
a `ResourceDefinition` (by `spec.ownerExtension`) still depends on it, and the
message names the dependents.

## List

Query parameters:

| Parameter | Applies to | Meaning |
| --- | --- | --- |
| `labelSelector` | list | `key=value` pairs separated by commas. All must match. |
| `limit` | list | Page size, 1–500. Omitted means everything. |
| `continue` | list | Token from the previous page's `metadata.continue`. |
| `involvedObject` | list events | `Kind/Name`, e.g. `Workload/survival`. |
| `reason` | list events | Event reason, e.g. `Unschedulable`. |
| `watch` | list | `true` streams instead of listing. |
| `resourceVersion` | watch | Resume after this revision. `0` or absent means "from now". |
| `section` | watch | `object` (default), `status`, or `lease`. |

Response:

```json
{
  "apiVersion": "io.github.sodinq.territory/v1",
  "kind": "WorkloadList",
  "metadata": { "resourceVersion": 42 },
  "items": [ { }, { } ]
}
```

`metadata.resourceVersion` is the highest revision in the page, so a client can
watch from there without missing updates. With `limit` omitted the whole list
is returned in one page.

## Watch

One JSON object per line, streamed until the client disconnects:

```json
{"type":"ADDED","object":{ }}
{"type":"MODIFIED","object":{ }}
{"type":"DELETED","object":{ }}
```

| Detail | Behaviour |
| --- | --- |
| Payload | The complete object, never a diff. A `status` watch merges the spec back in. |
| `DELETED` object | The object as it was before deletion. |
| Idle stream | A blank line is written every 30s so intermediaries keep the connection. JSON decoders skip it. |
| End of stream | The connection closes. Clients must re-list and watch again from the last seen revision. |
| Resumption | `resourceVersion=N` replays events after revision N. |

## Concurrency

| Situation | Result |
| --- | --- |
| `PUT` without `metadata.resourceVersion` | `409 Conflict`, nothing written. |
| `PUT` with a stale `metadata.resourceVersion` | `409 Conflict`, nothing written. |
| `DELETE?resourceVersion=N` with a stale revision | `409 Conflict`. |
| `DELETE` without `resourceVersion` | Deletes unconditionally. |
| `PUT .../status` | No revision precondition against the spec document (see [Objects](objects.md#who-writes-status)). |
| `POST` with an existing name | `409 AlreadyExists`. |

## Errors

Every error is a `Status` object:

```json
{
  "kind": "Status",
  "apiVersion": "io.github.sodinq.territory/v1",
  "status": "Failure",
  "message": "metadata.resourceVersion is required for updates; read the object and retry",
  "reason": "Conflict",
  "code": 409
}
```

| Code | Reason | Cause |
| --- | --- | --- |
| 404 | `NotFound` | Unknown kind, group/version or object. |
| 409 | `AlreadyExists` | Create over an existing name. |
| 409 | `Conflict` | Stale revision, missing revision, revision assertion failed, or deleting a `ResourceDefinition` whose instances still exist. |
| 422 | `Invalid` | Schema violation or failed validation. |
| 403 | `Forbidden` | Authorisation rejected. |
| 401 | `Unauthorized` | Authentication missing or invalid. |
| 405 | `MethodNotAllowed` | Status subresource on a kind that has none. |
| 500 | `InternalError` | Storage failure or an encoding fault. |
| 503 | `StorageUnavailable` | `/readyz` cannot reach etcd. |

## Metrics

Exposed on `/metrics`, labelled by route pattern (never by object name):

| Metric | Type | Labels |
| --- | --- | --- |
| `territory_apiserver_requests_total` | counter | `method`, `pattern`, `code` |
| `territory_apiserver_request_duration_seconds` | histogram | `method`, `pattern` |
| `territory_apiserver_active_watches` | gauge | — |
| `territory_controller_reconcile_total` | counter | `reconciler`, `outcome` (`ok`/`error`) |
| `territory_controller_reconcile_duration_seconds` | histogram | `reconciler` |
| `territory_scheduler_plan_duration_seconds` | histogram | - |
| `territory_control_plane_leader` | gauge | - (1 on the leader replica, 0 on followers) |
| `territory_storage_up` | gauge | - (1 while etcd is reachable) |
| `territory_node_ready` | gauge | `node` (1 while the node phase is `Ready`) |

`examples/observability/` has a Prometheus scrape config, alert rules
(`alerts.yml`) and a Grafana dashboard covering these; every alert names its
entry in [Operating a cluster](../operations.md).

## Agent session

Agents do not use the HTTP API for the control loop. They dial `:9444` with
mTLS and hold one bidirectional gRPC stream (`territory.agent.v1.AgentService`):

| Direction | Message | Meaning |
| --- | --- | --- |
| agent → control plane | `Heartbeat` | Renews the node's lease document. Small and frequent; it never touches node status, so it cannot contend with the node controller. |
| agent → control plane | `StatusReport` | Per-allocation phase, PID, restart count, last exit. |
| agent → control plane | `AllocationEvent` | Refused an allocation, with a reason. |
| control plane → agent | `AllocationUpdate` | The complete Allocation object as JSON. |
| control plane → agent | `AllocationDelete` | Stop and release the replica. |

A session starts with a full sync of the node's allocations, then a watch.
The certificate's CN must be `system:node:<name>`; the control plane refuses a
session that presents another node's identity, and refuses status writes for
allocations bound to a different node.

## Object shapes

See [Objects](objects.md) for every kind, its status fields and phases, and
[Workload manifests](workload.md) for the HCL that maps onto `Workload`.
