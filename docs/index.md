# territory

A Kubernetes-style orchestrator for Minecraft server clusters.

You declare what you want — a server version, a runtime, resources, plugins —
and a control plane places it on a node, starts the process, restarts it when
it crashes, and reports health. etcd holds the state; an agent on each machine
does the work.

```
                    control plane
        ┌───────────────────────────────────────┐
 trctl ►│  API server · scheduler · controllers │
        └───────────────────┬───────────────────┘
                            │ etcd (the only database)
        ┌───────────────────┴───────────────────┐
        │  node-01        node-02        node-03 │
        │  agent + supervisor, one per server    │
        └───────────────────────────────────────┘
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
