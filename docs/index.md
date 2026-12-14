# territory

A Kubernetes-style orchestrator for Minecraft server clusters.

You declare what you want — a server version, a runtime, resources, plugins —
and a control plane places it on a node, starts the process, restarts it when
it crashes, and reports health. etcd holds the state; an agent on each machine
does the work.

```mermaid
flowchart TB
    clients["trctl · API clients"]

    subgraph cp["Control plane"]
        api["API server<br/>scheduler · controllers"]
    end

    etcd[("etcd<br/>the only database")]

    subgraph nodes["Every node"]
        agent["agent"]
        sup["supervisor"]
        mc["Minecraft processes"]
    end

    clients -->|"HTTPS · mTLS"| api
    api <-->|"spec · status · lease"| etcd
    agent -->|"watch allocations · heartbeat"| api
    agent --> sup
    sup -->|"one process per server"| mc
```

## Status

Pre-0.1. The control plane is real and usable: resource model, etcd storage,
API server with watch, scheduler, node controller, CLI. The agent does not yet
connect, so nothing starts a Minecraft process. The tutorial is scoped to what
works today.

## Start here

| You want to… | Read |
| --- | --- |
| Learn by doing, in 10 minutes | [Tutorial: run a dev cluster](tutorial.md) |
| Look up a flag, field or endpoint | [Reference](reference/index.md) |
| Understand how it fits together | [Architecture](explanation/architecture.md) |
| Know what ships when | [Roadmap](explanation/roadmap.md) |
| Work on the code | [Contributing](contributing.md) |

The documentation is organised in four modes, and pages do not mix them:

- **Tutorial** — learning by doing, one path, no alternatives.
- **Reference** — complete and terse: every flag, field and endpoint.
- **Explanation** — why the system is shaped this way.
- **Contributing** — building, testing and conventions for this repository.
