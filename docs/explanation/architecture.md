# Architecture

Why territory is shaped the way it is. For the mechanics — flags, fields,
endpoints — use the [reference](../reference/index.md).

## The split

territory is a control plane, an agent per machine, and etcd between them.

```mermaid
flowchart LR
    clients["trctl · API clients"]
    cp["API server<br/>scheduler · controllers"]
    etcd[("etcd")]
    agents["agents, one per node"]
    sup["supervisor"]
    mc["Minecraft process"]

    clients -->|"HTTPS · mTLS"| cp
    cp <-->|"spec · status · lease"| etcd
    cp -->|"desired state"| agents
    agents -->|"watch · heartbeat"| cp
    agents -->|"owns"| sup
    sup -->|"start · restart · stop"| mc
```

Only the API server talks to clients. Only the control plane talks to etcd.
Only the agent touches processes. Each boundary exists because crossing it
couples things that fail independently: a crashed Minecraft server must not
need the API server, and an etcd outage must not kill a running world.

## Why etcd is the only store

A cluster has one authoritative state. Adding a second database means two
ordering systems, two failure modes, and a reconciliation problem between them
that the user eventually debugs at 3am. etcd gives the two primitives the
control loop needs: compare-and-swap on a revision, and a watch that resumes
from a revision. Everything else — the API, the CLI, the agent session — is
derived.

The cost is that losing etcd means losing cluster *state*, though not running
servers. That trade is stated up front rather than hidden.

## Why spec and status are separate documents

Kubernetes keeps both in one object and arbitrates writes with subresources.
territory splits them at the storage layer:

```
/territory/workloads/survival          spec + metadata   (control plane writes)
/territory/workloads/survival/status   status            (controller writes)
/territory/nodes/node-01/lease         heartbeat         (agent writes)
```

Three reasons:

- **Concurrency.** Both writers assert an etcd revision. Split documents mean a
  status write cannot revert a spec edit, and a spec write cannot drop a fresh
  status. One document forces every heartbeat to contend with an operator's
  change for the same revision.
- **Write volume.** A 10-second heartbeat touches one small key, not the node's
  whole status.
- **Single writer.** Each status document has exactly one writer, so the API
  server does not need to arbitrate status at all — it only enforces *who* may
  write it. The writer table is in the [object reference](../reference/objects.md#who-writes-status).

The cost is a merge on read. Reads are rarer than heartbeats.

## Why everything is level-triggered

Controllers never replay a sequence of events. They read current state, compute
the difference from desired state, and write only that difference. A controller
can therefore restart at any point, miss events, or process the same event
twice, and still converge.

The same principle is why the agent receives whole Allocation objects rather
than patches: a reconnecting agent applies the object idempotently and is
correct without knowing what it missed.

## Why the scheduler is a pure function

`Plan` takes a frame — workload, candidate nodes, existing allocations — and
returns decisions. It writes nothing. That makes placement testable with plain
structs, reproducible when tie-breaking by node name, and inspectable before
anything is committed.

Splitting the decision from the write is also what lets the atomic-bind work
land later without touching a single filter or score plugin.

Filters and scores are interfaces, not a static list, because placement rules
are the most likely thing an operator will want to change per cluster.

## Why the agent dials out

A node exposes no ports. The agent opens one long-lived stream to the control
plane; desired state flows down it, status and heartbeats flow up. That is the
difference between needing an inbound firewall rule per node and needing none.

It also means the control plane never has to discover or reach a node, so node
addresses stay informational and NAT is a non-issue.

## Why extensions are processes

A runtime extension is a separate OS process behind a gRPC contract, not an
imported package. Three consequences, all deliberate:

- A buggy or hostile extension cannot read the control plane's memory or etcd.
- The core binary does not grow a dependency for every Minecraft flavor.
- Capabilities in the manifest are granted, not discovered, so "what can this
  extension touch" has an answer that is not "whatever it imports".

0.1 runs the one runtime in-process because that was the shortest path to a
working control loop; the wire contract in `proto/` is already the shape the
process boundary will use, so moving it changes transport, not logic.

## Failure behaviour

| Failure | Effect | Why |
| --- | --- | --- |
| Agent loses the control plane | Servers keep running; agent reconnects and re-syncs | Reconciliation is event-driven and the supervisor holds its own state |
| Control plane loses etcd | No API, no new scheduling; running servers unaffected | Processes are owned by the agent, not the control plane |
| Node dies | Lease expires, node goes `NotReady`, its allocations are marked lost, the workload controller reschedules where state permits | A world that lived only on that machine is genuinely gone; pretending otherwise hides data loss |
| Server process crashes | The supervisor restarts it per `restart` policy and reports the exit code | Restart policy is a workload property, not a control plane one |
| Agent restarts | Re-registers and re-lists its allocations | Nothing is pushed to an agent that was not watching at the time |

A running server is never migrated between nodes. Its world is its state;
moving it means stopping it. Rescheduling after a failure is supported;
seamless handover is not, and the roadmap says so.

## Decisions that could have gone the other way

| Decision | Alternative | Why this one |
| --- | --- | --- |
| etcd as the only store | relational database | watch + compare-and-swap are the whole control loop; one ordering system |
| Spec and status separated | one document, subresources | independent revisions make independent writers actually safe |
| Whole objects sent to agents | patches | reconnects become idempotent |
| JSON over HTTP first, gRPC contract defined now | gRPC-first | the CLI needed an API; the proto shapes fix the transport change later |
| Placement computed in-process | scheduler service | testable today, replaceable later: filters and scores are the seam |
| HCL for user-authored files | YAML | one grammar to learn, one decoder to test; JSON stays the wire format, so `curl` still works |
| `api/` as its own module | one module | extension authors import the types without etcd, gRPC or cobra |
| Requirements are requested via etcd, not announced by agents | agent-push | a lost heartbeat must not be able to claim capacity |
