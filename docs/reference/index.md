# Reference

The lookup surface: every flag, field, endpoint and object the current build
accepts. Reference pages teach nothing and explain nothing; they list.

| Page | Covers |
| --- | --- |
| [CLI](cli.md) | `trctl` commands, flags, environment variables, exit codes |
| [Workload manifests](workload.md) | The HCL you write to declare servers |
| [Kinds defined at runtime](kinds.md) | `resourcedefinition` blocks, JSON Schema validation, manifests for runtime kinds |
| [Extensions](extensions.md) | Package layout, `extension.hcl`, capability grants, runtime extension process contract |
| [Cluster configuration](cluster.md) | `cluster.hcl` for the control plane and agent |
| [HTTP API](http-api.md) | Endpoints, verbs, query parameters, status codes, watch protocol |
| [Objects](objects.md) | Every resource kind and its status fields |
| [Roles and authorisation](rbac.md) | Role rules, certificate organizations, built-in roles, token `--role` |
| [Audit records](audit.md) | AuditRecord fields, coverage, query filters, retention and drop accounting |

## Conventions

- `<value>` is required, `[value]` is optional, `...` may be repeated.
- Backticked text is literal: a flag, field, value or command.
- In tables, `Default` says what happens when the field is omitted; `—` means
  there is no default because the field is required or does not apply.
- Field names in HCL are `snake_case`; the same field over HTTP is
  `camelCase`. The mapping is mechanical (`shutdown_grace_seconds` ↔
  `shutdownGraceSeconds`), and both names are listed where they differ.
- If something is not on these pages, the current build does not accept it.

## What the reference does not cover

- Why the system is built this way — see [Architecture](../explanation/architecture.md).
- How to accomplish a task — see the [tutorial](../tutorial.md).
- Unimplemented features. Where a page mentions one (for example `trctl init`),
  it says so and stops; the [roadmap](../explanation/roadmap.md) tracks when it
  arrives.
