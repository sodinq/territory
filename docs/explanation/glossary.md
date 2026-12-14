# Glossary

Terms used throughout the documentation. Where a term maps onto an API field,
the [object reference](../reference/objects.md) has the schema.

**Agent** — the process on every node that registers with the control plane,
watches the allocations bound to its node, and supervises their processes. It
dials out; it accepts no inbound connections.

**Allocation** — one replica of one workload bound to one node. The unit the
agent runs. Named `<workload>-<ordinal>`.

**Control plane** — the API server, scheduler and controllers. Clients and
agents talk only to the API server.

**Controller** — a reconcile loop that compares current state with desired
state for one kind and writes the difference. Level-triggered, never
event-replaying.

**Cordon** (`spec.unschedulable`) — mark a node so the scheduler places no new
replicas on it, without disturbing running ones.

**Desired state** — what the user asked for, stored in `spec`. Contrast
*observed state*.

**Extension** — an installed package that adds a runtime, controller or
resource kind. A separate process behind a gRPC contract, described by
`extension.hcl`.

**Finalizer** — a marker on `metadata.finalizers` that keeps an object alive
until a component finishes cleanup.

**Generation** (`metadata.generation`) — a counter that increments when the spec
changes. Status compares `observedGeneration` against it to say which spec it
describes.

**HCL** — the configuration language used for `cluster.hcl`, workload manifests
and extension manifests.

**Lease** — the node heartbeat record, stored separately from node status so a
frequent renewal is cheap. Expiry is what makes a node `NotReady`.

**Node** — one machine running an agent.

**Ordinal** — the 0-based replica index inside a workload. Stable, which is why
the allocation name and its data directory are stable.

**Observed state** — what the agent or a controller reported, stored in
`status`.

**Resource** — any object served by the API. Plural names are the URL and
storage path segment.

**Resource version** (`metadata.resourceVersion`) — the etcd revision of an
object's spec document. Echoed back on update to detect stale writes.

**Replica** — one running server instance. `replicas: 2` means two independent
processes with two worlds.

**Reconcile** — make actual state match desired state for one object.

**Runtime** — the part that knows how to turn an allocation into a process:
download the artifact, write configuration, return a command. `minecraft.paper`
is the first.

**Supervisor** — the agent component that owns process lifecycle: start, log
capture, restart policy, graceful stop.

**Spec** — desired state. Written by users and the control plane.

**Status** — observed state. Written by an agent or a controller, one writer
per document.

**Workload** — what a user declares: N replicas of a server with a runtime,
version, resources and plugins.
