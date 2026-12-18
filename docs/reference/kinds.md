# Kinds defined at runtime

A `ResourceDefinition` object makes the API serve a new resource kind without
restarting the control plane.

## `resourcedefinition` block

```hcl
resourcedefinition "<name>" {
  group              = "networking.io.github.sodinq.territory"
  version            = "v1"
  kind               = "ProxyGroup"
  plural             = "proxygroups"
  singular           = "proxygroup"
  short_names        = ["pg"]
  scope              = "Cluster"
  status_subresource = true
  schema = {
    type     = "object"
    required = ["members"]
    properties = {
      members = { type = "array", items = { type = "string" }, minItems = 1 }
    }
  }
}
```

| Argument | JSON field | Type | Meaning |
| --- | --- | --- | --- |
| `group` | `group` | string | API group; DNS subdomain containing a dot. `io.github.sodinq.territory` is reserved. |
| `version` | `version` | string | Lowercase letters and digits, starting with a letter. |
| `kind` | `kind` | string | Starts with an uppercase letter. |
| `plural` | `plural` | string | Lowercase letters and digits; the URL segment. |
| `singular` | `singular` | string | Optional; default is `kind` lowercased. |
| `short_names` | `shortNames` | list(string) | Optional lowercase aliases, e.g. `pg`. |
| `scope` | `scope` | string | Optional; `Cluster` (default). `Namespaced` is refused in 0.2. |
| `status_subresource` | `statusSubresource` | bool | Optional; serve `/<name>/status`. |
| `owner_extension` | `ownerExtension` | string | Optional; recorded for extension tooling. |
| `schema` | `schema` | object or string | Required. JSON Schema (draft 2020-12) for `spec`. |

`schema` is written as an HCL object, as a string containing JSON, or as
`jsonencode({...})`; all three produce the same stored JSON. The schema
validates `spec` only: `apiVersion`, `kind` and `metadata` are the API's own.

## Rules

- Kind name, plural, singular and short names are unique across every served
  kind, built-in and runtime. A definition that collides is accepted as an
  object but stays `Invalid` and its kind is not served.
- Each definition is owned by its object name (`proxygroups.networking.io.github.sodinq.territory`).
  Re-applying it replaces that definition's kind; `instanceCount` and the
  schema update too.
- A kind whose schema violates its instances cannot be removed while they
  exist: deleting the definition answers `409 Conflict` naming the count.
- Every definition carries the finalizer
  `io.github.sodinq.territory/resourcedefinition-protect`. A delete that still lands with
  instances present (for example one racing an instance create) marks the
  object for deletion instead of removing it: phase `Terminating`,
  `Established=False/Terminating` with the count in the message, and the kind
  stays served so its instances remain reachable. The controller removes the
  finalizer and the kind from discovery once the last instance is gone.
- Instances live under `/territory/resources/<group>/<version>/<plural>/<name>`
  (plus `/status` when `statusSubresource` is set).
- Discovery: the group appears in `GET /apis`, and its version in
  `GET /apis/<group>/<version>`.
- RBAC: the `operator` and `viewer` roles may only read runtime kinds; writes
  need `system:masters` (cluster-admin) in 0.2.

## ResourceDefinition status

| Field | Meaning |
| --- | --- |
| `phase` | `Established` when the kind is served, `Invalid` with the reason in `conditions`, `Terminating` while marked for deletion with instances left. |
| `observedGeneration` | Generation of the definition the control plane applied. |
| `instanceCount` | Live objects of the kind; refreshed when they are created or deleted, and re-counted on the controller's 30 s resync. |
| `conditions` | `Established`: `True`/`Established`, `False`/`Invalid` with the collision or schema message, or `False`/`Terminating` with the instance count while the object is being removed. |

## Instance manifests

With the definition above, an instance in HCL is a block typed by the kind,
plural, singular or short name; one label is the object name:

```hcl
proxygroup "tennismatch" {
  region  = "eu"
  members = ["alice", "bob"]
  rule {
    role  = "player"
    count = 10
  }
}
```

| Manifest rule | Behaviour |
| --- | --- |
| Block attributes | Become `spec` fields verbatim. |
| Repeated nested blocks | Become an array of objects under the block type (`rule: [{...}]`). |
| Nested block labels | Refused in 0.2. |
| `metadata.labels`, annotations | Not expressible in HCL blocks; write the object in JSON for labels and select with `-l`. |
| Output columns | `trctl get <plural>` shows `NAME` and `AGE`; `-o json` returns the object unchanged, including fields no schema property names. |

`trctl apply` sends spec-level schema failures back with the failing field
path, for example `422 Invalid: spec.region: must be one of "eu", "us"`.
