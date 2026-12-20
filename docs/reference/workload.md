# Workload manifest reference

Workloads are HCL. One file may contain any number of `workload` blocks:

```hcl
workload "<name>" {
  # attributes
  # blocks: java, server, resources, scheduling, restart, network, extensions,
  #         file, plugin
}
```

`<name>` must be a DNS-1123 subdomain: lowercase letters, digits, `-` and `.`,
starting and ending alphanumeric, at most 253 characters.

Apply with `trctl apply -f <file>`. The API server validates the result; this
page lists every accepted field.

## Attributes

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `runtime` | string | — (required) | Runtime ID. A bare name gets the `minecraft.` prefix, so `"paper"` means `"minecraft.paper"`. |
| `runtime_version` | string | latest | Pin the runtime implementation version. Not the Minecraft version. |
| `replicas` | number | `1` | Independent server processes. `0` scales to zero and keeps the object. |
| `labels` | map(string) | — | Labels on the Workload object. `io.github.sodinq.territory/` is reserved. |
| `shutdown_grace_seconds` | number | `30` | Wait before the supervisor kills the process. |

## `java`

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `version` | string | runtime default | Required Java major version, e.g. `"21"`. |
| `memory` | string | — | Heap size, passed as both `-Xmx` and `-Xms`. |
| `flags` | list(string) | — | Extra JVM flags, appended after the generated ones. |

## `server`

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `version` | string | — (required) | Minecraft server version, e.g. `"1.21.11"`. |
| `port` | number | `25565` | Game port. Stored as `0` when omitted, which the runtime reads as "default". |
| `eula` | bool | `false` | Acceptance of the Minecraft EULA. The runtime refuses to start when false. |
| `motd` | string | — | Server list description. |
| `world_name` | string | — | Level to load from the allocation directory. |
| `properties` | map(string) | — | Written verbatim into `server.properties`. Values must be quoted strings. |

## `resources`

Per-replica footprint. The scheduler places a replica only where this much is
free.

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `cpu` | string | `0` | `"4"` cores or `"1500m"` millicores. |
| `memory` | string | `0` | Bytes, e.g. `"8Gi"`. Should be at least `java.memory`. |
| `disk` | string | `0` | Bytes, e.g. `"20Gi"`. |

Quantity syntax: `Ki Mi Gi Ti Pi` (binary), `k K M G T P` (decimal), or a bare
number. Fractional values are accepted (`"1.5Ti"`). Negative values are
rejected.

## `scheduling`

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `selector` | map(string) | — | Label match against node labels. |
| `node_name` | string | — | Pin every replica to this node. |
| `spread` | bool | `false` | Prefer nodes that do not already run a replica of this workload. |
| `priority` | number | `0` | Reserved; the current build schedules in creation order. |

## `restart`

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `policy` | string | `"Always"` | `"Always"`, `"OnFailure"` or `"Never"`. |
| `max_attempts` | number | `0` | Consecutive restarts before the replica is marked failed. `0` means unlimited. |
| `backoff_seconds` | number | `5` | Base delay between restarts; doubles per attempt. |
| `max_backoff_seconds` | number | `300` | Cap on the delay. |

## `network`

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `port` | number | `0` | Port to publish. `0` lets the runtime choose. |
| `protocol` | string | `"tcp"` | `"tcp"` or `"udp"`. |
| `proxy_group` | string | — | Proxy fronting this workload. Not implemented. |

## `extensions`

Runtime-side plugins and mods. Each value is an object; `version` is the only
reserved key, and `config` is passed to the runtime as-is:

```hcl
extensions {
  luckperms = { version = "latest" }
  worldedit = { version = "7.3.0", config = { wand-item = "minecraft:stick" } }
}
```

## `file` and `plugin`

Declarative content staged into the allocation work directory before the runtime's
`Prepare`. `file` entries target paths relative to the work directory; `plugin`
entries target `plugins/<path>` (for runtimes that load plugins from `plugins/`).
Files are cached by SHA-256 in the node's shared artifact cache and copied in
before the runtime writes generated files, so `file { path = "server.properties" }`
acts as an overlay merged with the generated server port/world settings.

```hcl
file {
  path = "server.properties"
  text = "motd=Hello\nview-distance=8\n"
}

file {
  path = "config/custom.yml"
  text = "enabled: true\n"
}

plugin {
  path   = "LuckPerms.jar"
  url    = "https://example.invalid/LuckPerms-5.4.0.jar"
  sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

| Attribute | Type | Meaning |
| --- | --- | --- |
| `path` | string | Required. Portable slash-separated relative path; no leading `/`, `..`, `.`, empty segments, backslash, colon or NUL. `plugin.path` is relative to `plugins/`. |
| `url` | string | HTTP/HTTPS URL to download. Requires `sha256`. Mutually exclusive with `text`. |
| `text` | string | Inline file contents, at most 256 KiB per entry and 1 MiB total inline content per workload. Mutually exclusive with `url`. |
| `sha256` | string | 64 lowercase hex characters. Required for `url`; optional verification for `text`. Remote downloads are capped at 128 MiB. |

At most 128 entries are allowed across `file` and `plugin`. Duplicate targets
and a file/directory prefix collision (for example `config` and `config/a.yml`,
or `file.path = "plugins/x.jar"` and `plugin.path = "x.jar"`) are rejected.
Changing content changes the Workload generation and rolls replicas with the
configured `strategy`; files are replaced on the next process start, not
hot-reloaded. Path safety is rechecked by the agent when staging, including
refusing symlinked destinations.

## `strategy`

Rolling update budgets for allocation changes (spec edits that replace the
allocation template). Replicas are replaced under these budgets:

| Attribute | Type | Default | Meaning |
| --- | --- | --- | --- |
| `max_unavailable` | number | `1` | Maximum unavailable replicas while rolling: how many old replicas may be stopped before replacements are ready. `0` requires `max_surge > 0`. |
| `max_surge` | number | `0` | Maximum temporary replicas above `replicas` created ahead of stopping old ones. Surge allocations use the next free ordinals (names `<workload>-<replicas>`, ...). |
| `min_ready_seconds` | number | `0` | How long a replacement must stay Running and Ready before it counts as available for the next step. |

`max_unavailable = 0` with `max_surge = 0` is rejected when `replicas > 0`;
values must be 0-10000. Without a `strategy` block the controller rolls one
replica at a time (`max_unavailable = 1`, `max_surge = 0`). Changing only
`replicas` scales without restarting surviving ordinals. A single-world
survival server still disconnects while its process restarts.

## Validation rules

`trctl apply` succeeds only when all of these hold. Violations are rejected by
the API server with `422 Invalid`:

| Rule | Error mentions |
| --- | --- |
| `metadata.name` is a DNS-1123 subdomain | `name` |
| label keys and values fit the DNS label rules | `label` |
| `runtime` is non-empty | `spec.runtime` |
| `replicas >= 0` | `spec.replicas` |
| `server.version` is non-empty | `spec.server.version` |
| `server.port` is within 0–65535 | `spec.server.port` |
| `restart.policy` is `Always`, `OnFailure` or `Never` | `spec.restart.policy` |
| `strategy` values are 0-10000 and `max_unavailable`/`max_surge` are not both 0 with replicas > 0 | `spec.strategy` |
| content paths are relative and clean (no `..`, `.`, empty segments, `\`, `:`, NUL) | `path` |
| each content entry has exactly one of `url` or `text`; remote URLs are HTTP(S) with `sha256`; inline sizes and entry count stay within limits | `spec.files`, `spec.plugins`, `sha256`, `text`, `url` |
| `cpu`, `memory`, `disk` parse as quantities | the field path |
| `java.memory <= resources.memory` when both are set | both fields |

## Complete example

`examples/workload-paper.hcl` in the repository is a full manifest. Minimal
version:

```hcl
workload "survival" {
  runtime = "paper"

  server {
    version = "1.21.11"
    eula    = true
  }
}
```
