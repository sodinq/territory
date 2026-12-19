# Audit records reference

## AuditRecord object

`AuditRecord` is an append-only cluster-scoped built-in kind
(`io.github.sodinq.territory/v1`, plural `audit`, short name `ar`). Records are
stored under `/territory/audit/<unixnano>-<random>`; the object name sorts
chronologically and is a valid DNS-1123 name.

| `spec` field | Type | Meaning |
| --- | --- | --- |
| `time` | timestamp | Request completion time (RFC3339). |
| `user` | string | Caller certificate common name; `system:anonymous` for join or unauthenticated dev calls. |
| `verb` | string | `create`, `update`, `update-status`, `delete`, `restore`, `join`, `migrate`, `install-extension`. |
| `kind` | string | Target kind, e.g. `Workload`, `Node`, `Backup`, `Storage`, `Extension`. |
| `name` | string | Object name when known. |
| `outcome` | string | `Success` for status code < 400, else `Failure`. |
| `code` | number | HTTP status code seen by the client (200/201/4xx/5xx); agent allocation writes use 200/500. |
| `source` | string | Source address (host part of the connection) or node name for agent writes. |
| `requestId` | string | `X-Request-Id` header when supplied, otherwise a generated 8-hex id. |
| `detail` | string | Request path, or the agent status detail. |

Recorded mutations: every mutating HTTP request handled by the API server —
create, update, status update, delete, backup restore, bootstrap join,
extension package install, stored-record migration — and each agent-driven
allocation status write (`user: system:node:<name>`, `verb: update-status`).
Reads (GET/HEAD/OPTIONS), watches and failed authentication that never reaches
a handler do not produce records.

## Write path and durability

Records are enqueued to a bounded in-memory queue (default 1024) and written by
a background worker; a request never waits for its audit record. A full queue
or a failed write logs `audit record dropped` with the reason, increments
`territory_apiserver_audit_dropped_total`, and calls the drop hooks. The trail
is therefore best-effort: a burst or storage outage can leave gaps, which is
why the counter is exported and alerted (`TerritoryAuditDropped`).

## Querying

| Method | Path | Auth |
| --- | --- | --- |
| `GET` | `/apis/io.github.sodinq.territory/v1/audit` | Cluster-admin only (`403` otherwise). |
| `GET` | `/apis/io.github.sodinq.territory/v1/audit/{name}` | Cluster-admin only. |

Query parameters: `user=<name>` exact match, `kind=<Kind>` exact match,
`since=<duration|RFC3339>` (for example `1h` or `2026-12-18T12:00:00Z`).
Creating, updating, deleting or writing status of an `AuditRecord` over HTTP is
refused with `405 MethodNotAllowed`; only the control plane writes them.

```console
$ trctl get audit --user ops-box --since 1h --kind Workload
TIME                        USER     VERB    KIND      NAME      OUTCOME  CODE  SOURCE
2026-12-18T12:00:00Z        ops-box  create  Workload  survival  Success  201   10.0.0.5
```

`trctl get audit` columns: `TIME USER VERB KIND NAME OUTCOME CODE SOURCE`,
newest first. `--user`, `--since`, `--kind` are valid only with `get audit`.

## Retention

`cluster.hcl` configures `audit { retention = "168h" }` (default `168h`; `0s`
disables pruning). The leader-only `audit-retention` controller watches
`AuditRecord` changes and deletes records whose `spec.time` is older than the
cutoff; it logs each prune batch. Invalid or negative durations fail config
load. See [cluster configuration](cluster.md#audit) and the runbook in
[operations](../operations.md#audit-retention-and-drops).
