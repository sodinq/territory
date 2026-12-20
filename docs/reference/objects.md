# Object reference

Every object is `apiVersion`, `kind`, `metadata`, then `spec` and/or `status`.
Kind names, plurals and short names are in the [CLI reference](cli.md#kinds).

## `metadata`

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | string | Identity within the kind. DNS-1123 subdomain; immutable. |
| `namespace` | string | Reserved; everything is cluster-scoped. Always empty in this build. |
| `uid` | string | Assigned by the API server on create; never changes. |
| `resourceVersion` | int64 | etcd mod revision of the spec document. Echo it back to update. |
| `generation` | int64 | Increments when the spec changes. Status reports `observedGeneration` against it. |
| `labels` | map(string) | Selector-matchable. `io.github.sodinq.territory/` is reserved. |
| `annotations` | map(string) | Free-form; never used for scheduling. |
| `creationTimestamp` | RFC 3339 | Set once on create. |
| `deletionTimestamp` | RFC 3339 | Set while finalizers remain. |
| `finalizers` | list(string) | Components that must finish before removal. |
| `ownerReferences` | list | Ownership; `controller: true` marks the reconciling owner. |

## `conditions`

| Field | Type | Meaning |
| --- | --- | --- |
| `type` | string | Positive-polarity statement: `Ready`, `Scheduled`, `AgentConnected`. |
| `status` | string | `True`, `False`, `Unknown`. |
| `reason` | string | Machine-readable cause, e.g. `LeaseExpired`. |
| `message` | string | Human-readable detail. |
| `lastTransitionTime` | RFC 3339 | When `status` last changed. |
| `observedGeneration` | int64 | Generation this observation describes. |

## Node

One machine running an agent. Cluster-scoped.

`spec`:

| Field | Type | Meaning |
| --- | --- | --- |
| `region`, `zone` | string | Topology hints for spreading. |
| `capacity` | object | `cpuMillicores`, `memoryBytes`, `diskBytes`, `maxWorkloads`. |
| `unschedulable` | bool | Cordon: no new replicas; running ones are left alone. |
| `address` | string | Routable node address (IP or DNS name, no port) other nodes use to reach allocations. Set by the agent at Register (`--address`, `agent.address`, or a detected non-loopback interface); loopback only when explicitly configured. The control plane never dials in. |
| `leaseDurationSeconds` | int32 | Silence tolerated before `NotReady`. Default 40. |

`status`:

| Field | Type | Meaning |
| --- | --- | --- |
| `phase` | string | `Pending`, `Ready`, `NotReady`. |
| `conditions` | list | `Ready` with reason `HeartbeatFresh`, `LeaseExpired`, `NoHeartbeat` or `Deleting`. |
| `allocatable` | object | `capacity` minus system reservations. |
| `allocated` | object | Sum of the requests bound here. |
| `runningAllocations` | int32 | Allocations in `Running`. |
| `agent` | object | `version`, `os`, `arch`, `javaVersions`, `runtimes`, `startedAt`. |
| `lastHeartbeatTime` | RFC 3339 | Most recent lease renewal. |
| `observedGeneration` | int64 | Node generation the agent applied. |

The lease lives in a separate record (`/territory/nodes/<name>/lease`) with
`holderIdentity`, `renewTime` and `durationSeconds`, so a 10-second heartbeat
never rewrites the status document.

## Workload

What you ask for; authoring reference in [Workload manifests](workload.md).

`status`:

| Field | Type | Meaning |
| --- | --- | --- |
| `phase` | string | `Pending`, `Scheduling`, `Running`, `Degraded`, `Failed`, `Stopped`. |
| `observedGeneration` | int64 | Spec generation this status describes. |
| `replicas` | int32 | Desired count, copied from spec. |
| `readyReplicas` | int32 | Replicas whose allocation is `Running`. |
| `allocations` | list(string) | Names of owned allocations. |
| `conditions` | list | `Ready`, `Scheduled`. |

## Allocation

One replica bound to one node, named `<workload>-<ordinal>`. Cluster-scoped.

`spec` is immutable after creation except `stop`:

| Field | Type | Meaning |
| --- | --- | --- |
| `workloadName`, `nodeName` | string | Binding. |
| `ordinal` | int32 | Replica index, stable for the allocation's life. |
| `workloadGeneration` | int64 | Workload generation it was cut from. |
| `runtime`, `runtimeVersion` | string | Copied from the workload. |
| `java`, `server`, `resources`, `network`, `extensions` | object | Copied from the workload so the agent needs no extra read. |
| `files`, `plugins` | list | Copied declarative content entries from the workload (target path, URL or inline text, optional/required SHA-256); `plugins` paths are relative to `plugins/`. |
| `stop` | bool | Requests a graceful shutdown without deleting the object. |

`status`:

| Field | Type | Meaning |
| --- | --- | --- |
| `phase` | string | See the table below. |
| `observedGeneration` | int64 | Allocation generation the agent applied. |
| `pid` | int32 | Process ID; `0` when stopped. |
| `workDir` | string | Absolute data directory. |
| `restartCount` | int32 | Supervisor-initiated restarts. |
| `startedAt` | RFC 3339 | Current process start. |
| `lastExitCode`, `lastExitReason` | int32, string | Most recent exit. |
| `conditions` | list | `Ready` for this replica: `True`/`Ready` once the runtime accepts connections on its ready address, `False`/`NotReady` while Running but not yet accepting, `False` with the phase as reason otherwise. 1.0 agents that do not report readiness are treated as ready once Running. |
| `agentMessage` | string | Progress note or last error. |
| `endpoint` | string | Routable `host:port` other nodes reach this allocation on, derived from the Node's `spec.address` and the effective server port (default 25565). Empty until the node address is known; only set for allocations whose node has reported one. |
| `restoredSnapshot` | string | Snapshot restored into this allocation's work directory before `Prepare`, if any. |
| `restoredSnapshotSource` | string | `sourceNode` recorded on that snapshot, when known. |
| `freshWorld` | bool | True when no snapshot existed for this workload/ordinal and the runtime started with a new world. |

| `phase` | Meaning |
| --- | --- |
| `Pending` | Created by the scheduler, not yet acknowledged. |
| `Preparing` | Downloading artifacts, writing configuration. |
| `Running` | Process up. |
| `Terminating` | Graceful stop in progress. |
| `Succeeded` | Exited cleanly and the restart policy is satisfied. |
| `Failed` | Could not start, or restarts exhausted. |

## Extension

An installed package. Cluster-scoped.

| `spec` field | Type | Meaning |
| --- | --- | --- |
| `version` | string | Installed version. |
| `platform` | string | `ControlPlane` or `Agent`. |
| `capabilities` | list(string) | Capability IDs it provides. |
| `manifest` | object | The parsed `extension.hcl` at install time. |
| `executablePath` | string | Entrypoint relative to the version directory. |
| `checksum` | string | SHA-256 package digest over `extension.hcl` and every package file (excluding `extension.sig`), in sorted path order. |
| `signed` | bool | True when the installed package carried an ed25519 signature. |
| `signerKey` | string | `base64:<raw public key>` when the signature verified against `extensions.trusted_keys`; empty if unsigned or signed by an untrusted key in non-strict mode. |
| `nodeNames` | list(string) | Restrict an agent extension to specific nodes; empty means all eligible. |

| `status` field | Type | Meaning |
| --- | --- | --- |
| `phase` | string | `Pending`, `Installed`, `Running`, `Degraded`, `Failed`. For agent-platform extensions it is merged from the nodes' reports: `Running` while any node reports a running process, `Degraded` when none do and one reports a failure. |
| `observedGeneration` | int64 | Extension generation the host applied. |
| `installedNodes` | list(string) | Nodes whose agent reports the extension running; sorted. |
| `conditions` | list | `Ready`: `True`/`Installed` once the package is on disk, `True`/`Running` from the host handshake, `False` with reason `Invalid`, `StartFailed`, `HandshakeFailed` or `Exited` when the process cannot serve. Message carries the reporting node for agent extensions (`node-01: pid 42`). |
| `message` | string | Progress note or last error. |

The manifest schema is `examples/extension-paper.hcl` in the repository; each
field there maps to this object's `manifest`.

## BootstrapToken

A join credential. Only the SHA-256 of the token is stored.

| `spec` field | Type | Meaning |
| --- | --- | --- |
| `tokenHash` | string | Hex SHA-256 of the plaintext token. |
| `description` | string | Human note. |
| `expiresAt` | RFC 3339 | When it stops being accepted. |
| `usages` | list(string) | `join-agent`, `join-control-plane`. |
| `nodeName` | string | Pins the token to one node identity. |
| `nodeLabels`, `nodeRegion`, `nodeZone` | object, string, string | Stamped onto the registering node. |
| `revoked` | bool | Invalidates it immediately. |

| `status` field | Type | Meaning |
| --- | --- | --- |
| `usedBy` | string | Node that exchanged it. |
| `usedAt` | RFC 3339 | First exchange. |
| `uses` | int32 | Successful exchanges. |

## ResourceDefinition

Declares a resource kind the API serves. The manifest block, JSON Schema rules
and limits are on [Kinds defined at runtime](kinds.md).

| `spec` field | Type | Meaning |
| --- | --- | --- |
| `group`, `version`, `kind`, `plural`, `singular` | string | Identity. `group` needs a dot and may not be `io.github.sodinq.territory`; kind, plural, singular and short names are unique across all served kinds. |
| `shortNames` | list(string) | Alternative names. |
| `scope` | string | `Cluster`. `Namespaced` is refused in 0.2. |
| `statusSubresource` | bool | Whether `/<name>/status` is served. |
| `builtin` | bool | Compiled into the control plane; a definition may not set it. |
| `ownerExtension` | string | Extension that registered the kind. |
| `schema` | object | Required. JSON Schema (draft 2020-12) applied to every instance's `spec`. |

| `status` field | Type | Meaning |
| --- | --- | --- |
| `phase` | string | `Established` when the kind is served, `Invalid` with the reason in `conditions`, `Terminating` while marked for deletion with instances left. |
| `observedGeneration` | int64 | Definition generation the control plane applied. |
| `instanceCount` | int32 | Live instances of the kind; refreshed when instances are created or deleted. |
| `conditions` | list | `Established`: `True`/`Established` or `False`/`Invalid`. |

## Event

Something a controller or the control plane noticed about an object:
scheduled, unschedulable, phase changed, node lost. Best-effort history, not
state — nothing reconciles from events. Cluster-scoped.

| Field | Type | Meaning |
| --- | --- | --- |
| `involvedObject` | object | `kind` and `name` of what the event is about. |
| `type` | string | `Normal` or `Warning`. |
| `reason` | string | Short machine-readable cause, e.g. `Scheduled`, `Unschedulable`, `NodeLost`, `Failed`, `Running`. |
| `message` | string | Human-readable detail. |
| `source` | string | Component that reported it, e.g. `workload-controller`. |
| `count` | int32 | Repeats of the same cause are coalesced into one event; this is how many times it happened. |
| `firstTimestamp`, `lastTimestamp` | RFC 3339 | First and most recent occurrence. |

The event name is derived from the object and reason (`survival.unschedulable`),
which is what makes coalescing work: one event per cause per object, with a
count. Sources that report events: `workload-controller` (`Scheduled`,
`Unschedulable`), `allocation-controller` (`NodeLost`, `Stopped`),
`agent-session` (`Registered`, allocation phase names, `Failed`).

## WorldSnapshot

Archive metadata for one workload replica's world directories (cluster-scoped,
`worldsnapshots`, short name `ws`). The payload lives in `worlds.dir`,
content-addressed by SHA-256; records are immutable and written by the agent
snapshot protocol or import endpoint.

| `spec` field | Type | Meaning |
| --- | --- | --- |
| `workloadName`, `ordinal` | string, int32 | The replica slot this archive belongs to. |
| `sha256` | string | 64 lowercase hex SHA-256 of the archive bytes. |
| `sizeBytes` | int64 | Archive size in bytes. |
| `format` | string | Archive format, default `tar` (uncompressed). |
| `sourceNode` | string | Node that uploaded the snapshot. |
| `runtime` | string | Runtime id copied from the allocation. |
| `reason` | string | Why it was taken (`stop`, `manual`, `import`). |

Archive payload is the world directories (`level.dat`, `region/`, `entities/`,
`poi/`, `data/`, `playerdata/`, `stats/`, `advancements/`, `datapacks/`, and
the `_nether`/`_the_end` dirs). HTTP writes are refused `405`; download/import
endpoints are cluster-admin only (see [HTTP API](http-api.md)).

## Role

`spec.rules[]` each carries `verbs` (`get`, `list`, `watch`, `create`,
`update`, `delete`, `*`), `kinds` (kind names or `*`) and optional `names`
(glob patterns against `metadata.name`). A certificate organization
`territory:role:<name>` activates the `Role` named `<name>`. Rules are
additive and default-closed; a `Role` may not grant writes to `Role`,
`BootstrapToken` or `AuditRecord`, admin-only verbs (`backup`, `restore`,
`migrate`), or wildcard kinds with write verbs. See
[Extensions](../authoring-extensions.md) and the CLI role workflow.

## AuditRecord

Append-only trail written by the control plane (`spec.time`, `user`, `verb`,
`kind`, `name`, `outcome` (`Success`/`Failure`), `code`, `source`, `requestId`,
`detail`). Stored under `/territory/audit/`, queryable by cluster-admin only
via `trctl get audit --user --since --kind`, and pruned by `audit.retention`.

## Who writes status

| Object | `spec` writer | `status` writer |
| --- | --- | --- |
| Node | join flow, or an operator for labels and cordon | the node controller, from the node's lease |
| Workload | you (`trctl apply`) | workload controller |
| Allocation | scheduler on create, workload controller for `stop` | the node's agent, plus the allocation controller for the initial `Pending` and for `Failed`/`Succeeded` once the node is gone |
| Extension | installer | extension host |
| BootstrapToken | operator or join flow | join flow |
| ResourceDefinition | installer | extension host |

Events are written by controllers and the agent session through the in-process
recorder; they are read through the API like any other kind.

Allocation status is the one document with two writers, because the agent
cannot report after its node disappears; the control plane writes the final
state in that case.

Nothing else may write those documents. That is why a status write carries no
precondition against the spec document: there is exactly one writer per status,
and the API server's authoriser enforces which principal that is.

The node's liveness is the one thing that does not live in status: the agent
session renews `/territory/nodes/<name>/lease` (holder, renew time, duration)
on every heartbeat, and the node controller mirrors the result into
`status.phase`, `status.conditions` and `status.lastHeartbeatTime`. Two writers
sharing one document would only fight over its revision.
