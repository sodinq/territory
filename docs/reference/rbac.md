# Roles and authorisation reference

## Role object

`Role` is a cluster-scoped built-in kind (`io.github.sodinq.territory/v1`,
plural `roles`, short name `rl`). HCL form:

```hcl
role "release-manager" {
  rule {
    verbs = ["get", "list", "watch", "create", "update"]
    kinds = ["Workload", "Allocation"]
    names = ["survival*"] # optional
  }
}
```

| Rule field | Type | Meaning |
| --- | --- | --- |
| `verbs` | list(string) | `get`, `list`, `watch`, `create`, `update`, `delete`, or `*`. |
| `kinds` | list(string) | Kind names, or `*` for read-only wildcard. |
| `names` | list(string) | Optional glob patterns (`path.Match`) against `metadata.name`. When set, object-scoped verbs need a matching name and collection verbs (`list`/`watch` with no name) do not match that rule. |

Rules are additive and default-closed: an identity is allowed when any rule of
any of its roles matches. `spec.rules` must declare at least one rule and each
rule needs non-empty `verbs` and `kinds`. A `Role` may not grant:

- write verbs (`create`, `update`, `delete`, `*`) on `Role`, `BootstrapToken`
  or `AuditRecord`;
- write verbs with wildcard kind `*` (list kinds explicitly);
- cluster-admin-only verbs `backup`, `restore`, `migrate` or unknown verbs.

## Certificate organizations

| Organization | Effect |
| --- | --- |
| `system:masters` | Built-in cluster-admin: all verbs, all kinds, including audit queries and backups. |
| `territory:operators` | Built-in operator: read everything (except audit), read/write Workload, Allocation and Node. |
| `territory:viewers` | Built-in viewer: read everything except audit. |
| `system:nodes` | Built-in agent identity (`system:node:<name>`): registration, own node, own allocations, extension reads/downloads. |
| `territory:role:<name>` | Activates the stored `Role` named `<name>`; looked up from storage on each authorization decision so rule changes apply without a restart. |

Role names are DNS-1123 names; `system:*` names are reserved and cannot be
created or bound; `system:masters` cannot be derived from a `Role`.
`trctl token create --role <name>` binds an existing Role to a join token;
`trctl join` stores the organization on the issued certificate alongside
`system:nodes` and refuses a token naming a missing Role with `422`.

`GET /apis/io.github.sodinq.territory/v1/audit` and `GET .../audit/{name}` are
cluster-admin only regardless of Role rules. `trctl get roles` lists Role
objects with their rule count; `trctl describe role <name>` prints the spec.

See [CLI](cli.md) for `token create --role` and `get roles`, and
[Objects](objects.md#role) for the API shape.
