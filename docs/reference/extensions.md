# Extensions

An extension is a directory with an `extension.hcl` manifest and the files it
names. The control plane stores uploaded packages; the agent runs `agent`
platform packages installed on the node and exposes their runtimes under the
manifest id.

## Package layout

```
<extensions_dir>/<id>/<version>/
|-- extension.hcl
|-- extension.sig         optional ed25519 signature (not part of the digest)
|-- bin/<entrypoint>      executable, named by manifest.entrypoint (subdirs allowed)
`-- <other files>         recursive; flat packages remain accepted
```

- Version directories are kept after an upgrade; installing an older version
  again rolls back to what is on disk.
- Uploads are `multipart/form-data` via `trctl extension install`, capped at
  64 MiB; files may be nested in subdirectories (portable slash-separated
  relative paths, no hidden/`..`/empty/backslash/colon/NUL segments, no
  symlinks). The entrypoint is a relative package path to one regular file and
  is marked executable.
- `spec.checksum` is the SHA-256 package digest over `extension.hcl` and every
  package file (excluding `extension.sig`), in sorted path order with encoded
  sizes/content delimiters. Changing any file, manifest or nested resource
  changes the digest; reinstalling the same version with a different digest or
  signature is refused (`409`).

## Signing and trusted keys

```console
$ trctl extension sign ./my-extension --key ./release.key
public key: base64:<raw 32-byte key>
signed my-extension 0.1.0: ./my-extension/extension.sig
```

`sign` creates the PEM PKCS#8 ed25519 private key if `--key` does not exist;
keep it secret. `extension.sig` holds the base64 64-byte ed25519 signature over
`territory-extension-v1\n<package digest>` (same digest as `spec.checksum`).

```hcl
cluster "prod" {
  extensions {
    require_signature = true
    trusted_keys = [
      "/etc/territory/keys/release.pub",
      "base64:<raw 32-byte base64 public key>",
    ]
  }
}
```

`trusted_keys` entries are file paths (PEM `PUBLIC KEY` or a base64 raw 32-byte
key file) or `base64:`-prefixed raw public keys. Multiple keys support
rotation: add the new key, sign and install packages, then remove the old key.
With `require_signature = true` (enabled at the control plane API), uploads of
unsigned packages fail `422` with an unsigned message and packages signed by a
key outside `trusted_keys` fail `422` naming `extensions.trusted_keys`.
Without strict mode, unsigned and signed-by-unknown-key packages install;
signatures are verified when keys are configured and recorded on the
`Extension` (`spec.signed`, `spec.signerKey` when verified), and `extension
list` shows `SIGNED` as `no`, `yes`, or `unverified`. Agents receive the
signature with the package download and preserve `extension.sig` on disk;
enforcement is central at upload/install. Flat/unsigned 1.0 packages remain
installable with strict mode off (`host_api = "v1"` unchanged).

## `extension.hcl`

```hcl
extension "minecraft.paper" {
  version      = "0.1.0"
  platform     = "agent"
  entrypoint   = "paper-extension"
  host_api     = "v1"
  capabilities = ["runtime.minecraft.paper"]
  requires     = ["filesystem.workload-dirs", "filesystem.artifact-cache"]
}
```

| Field | Meaning |
| --- | --- |
| label | Extension id: DNS-1123 name, also the runtime id for runtime extensions. |
| `version` | Letters, digits, dots, `+`, `-`; must match the version directory. |
| `platform` | `agent` (default) or `control-plane`. |
| `entrypoint` | Relative package path to one regular file (subdirectories allowed, portable slash path; no traversal/symlinks). |
| `host_api` | `v1` or empty. |
| `capabilities` | What the binary provides: `runtime.<name>` or `controller.<name>`. |
| `requires` | Grants it needs, drawn from the catalogue below. |
| `writes` | Kind names a controller extension may write beyond its own `resource` blocks, e.g. `["Workload"]`; each must look like a kind name. |
| `resource` blocks | Kinds the extension registers (`group`, `version`, `kind`, `plural`, optional `scope`). A controller extension is called for every change of these kinds. |

### Capability grant catalogue

| Grant | Means |
| --- | --- |
| `filesystem.workload-dirs` | Read and write the `WorkDir` of the allocations handed to it. Required for any runtime extension (`Prepare`/`Stop`/`Cleanup` refuse without it). |
| `filesystem.artifact-cache` | See the node-wide `ArtifactDir` and `RuntimeDir`. Without it those fields are sent empty. |
| `resources.read` | Reserved: in the catalogue, no read RPC exists in 0.2; controllers receive the watched object in the request. |
| `resources.write` | Required for every controller write (`APPLY`, `UPDATE_STATUS`, `DELETE`); refused without it. |
| `resources.watch` | Reserved: in the catalogue, no watch RPC exists in 0.2; the host watches the `resource` kinds for the controller. |

A `requires` entry outside the catalogue makes the manifest invalid. A binary
that reports a capability the manifest does not declare for it is refused at
handshake, and so is a binary that omits one the manifest declares.

For the task walkthrough — building a runtime or controller, packaging it and
testing it — see [Authoring extensions](../authoring-extensions.md).

## Content provider extensions

A content provider is an ordinary control-plane controller extension that
watches `Workload` and resolves `spec.content` locks into checksummed artifact
URLs and destinations. The shipped `content.modrinth` extension does this for
Modrinth (exact version lock, primary file, SHA-512 from the Modrinth API):
plugin content is placed in `plugins/<filename>`, mod content in
`mods/<filename>`. The provider writes its resolution into the Workload
annotation `io.github.sodinq.territory/content-resolved.<provider>` using the
`PATCH_METADATA` write operation, which merges metadata without changing the
Workload spec or generation. The workload controller waits for every
requirement to resolve (event `ContentPending` otherwise), then copies the
resolved files into Allocation `spec.files` and rolls replicas when locks
change. Core still revalidates paths/checksums and stages atomically; the
provider only resolves content identity/location.

```hcl
extension "content.modrinth" {
  version    = "0.1.0"
  platform   = "control-plane"
  entrypoint = "modrinth-controller"
  capabilities = ["controller.content"]
  requires     = ["resources.read", "resources.write"]
  writes       = ["Workload"]
  resource {
    group   = "io.github.sodinq.territory"
    version = "v1"
    kind    = "Workload"
    plural  = "workloads"
    scope   = "Cluster"
  }
}
```

`just extension-packages` builds it alongside the runtime and ProxyGroup
packages; install it with `trctl extension install content.modrinth --source
dist/extensions/content.modrinth/0.1.0` and then lock content in
Workloads with repeatable `content "content.modrinth" { ... }` blocks; multiple
providers (for example `content.modrinth` plus `content.curseforge`) can supply
different requirements in the same Workload. CurseForge or other providers follow the same contract and
annotation key; their extension defines the destination path (for example
`plugins/`, `mods/`, or `config/`), while the core validates it as a safe
relative path.

## Runtime extensions

An `agent` extension whose id is a runtime id (for example `minecraft.paper`).
The agent registers each one under the manifest id (superseding a compiled-in
runtime with the same name) and starts its process under `internal/host`.

Packages reach the node two ways:

| Source | Behaviour |
| --- | --- |
| Control plane (`trctl extension install`) | The agent lists `Extension` objects every 15 s, filters `platform = Agent`, downloads each package (`GET .../extensions/{name}/package`), installs it under `<data-dir>/extensions/<id>/<version>/` and starts it. An upgrade stops the old process, installs the new version (old directories stay) and starts the new one. Removing the `Extension` object stops the process, unregisters the runtime and deletes the package directory. |
| Node disk | Packages already under `<data-dir>/extensions/<id>/<version>/` are started for ids the control plane does not list; the highest version per id wins. A control-plane entry for the same id takes over from a local package. |

| Flag | Default | Meaning |
| --- | --- | --- |
| `territory-agent --extensions-dir` | `<data-dir>/extensions` | Where packages live on the node. |
| `territory-agent --api-server` | derived from `--control-plane` (same host, port 9443, scheme follows `--insecure`) | Control-plane HTTP API used for listing and downloading packages; `TERRITORY_SERVER` sets it too. |
| `territory-agent` config `ExtensionSyncInterval` | 15 s | How often the node re-checks the control plane. |

### Status writeback

The agent sends each host transition (`ExtensionStatus` on the agent
session). The control plane merges reports per node into the `Extension`:

| Field | Rule |
| --- | --- |
| `status.installedNodes` | Sorted list of nodes whose process reports `Running`; a node reporting `Degraded`, `Failed` or `Stopped` leaves the list. |
| `status.phase` | `Running` while any node is in `installedNodes`, `Installed` when the last node stopped cleanly, otherwise the failing report's phase (`Degraded`). |
| `status.message` | `<node>: <host message>`, e.g. `node-01: pid 4210`. |
| `status.conditions` | `Ready=True` with the report's reason while running, `Ready=False` with `Exited`/`HandshakeFailed`/... when degraded. |

A report naming a version other than `spec.version` is ignored (the control
plane has moved on), and agents cannot write the status of `ControlPlane`
extensions. The agent re-sends its whole map on every session, so a reconnect
restores the control plane's view.

#### Shipped runtimes

`cmd/territory-runtime` is the runtime extension binary: it serves
`minecraft.paper` or `minecraft.vanilla` (chosen by the extension id the host
passes) over the socket, using `internal/runtimehost`.

```console
$ just extension-packages
packaged minecraft.paper 0.1.0 -> dist/extensions/minecraft.paper/0.1.0
packaged minecraft.vanilla 0.1.0 -> dist/extensions/minecraft.vanilla/0.1.0
packaged minecraft.velocity 0.1.0 -> dist/extensions/minecraft.velocity/0.1.0
packaged networking.proxy 0.1.0 -> dist/extensions/networking.proxy/0.1.0
packaged content.modrinth 0.1.0 -> dist/extensions/content.modrinth/0.1.0
$ trctl extension install minecraft.vanilla --source dist/extensions/minecraft.vanilla/0.1.0
```

| Runtime | Server jar | Notes |
| --- | --- | --- |
| `minecraft.paper` | PaperMC Fill v3 API, newest `STABLE` build, SHA-256 verified, cached in the artifact directory | The same implementation the agent compiles in; installing the extension moves it out of process. |
| `minecraft.vanilla` | Mojang's version manifest v2, server jar checked against the published SHA-1, cached at `<artifact_dir>/vanilla/<version>/server.jar` | A jar already in that path is trusted and used without a network call. |
| `minecraft.velocity` | PaperMC Fill v3 project `velocity`, newest `STABLE` build, SHA-256 verified, cached in the artifact directory | A proxy: writes `velocity.toml` (bind, MOTD, `[servers]`, `try`) from the allocation's `minecraft.velocity` extension config (`backends`, optional `try`); runs `java -jar velocity.jar` without `nogui`. |

Paper and Vanilla write `eula.txt`, `server.properties` and `logs/` through the
shared `internal/agent/runtime/minecraft` helpers and launch `java ... -jar
<absolute jar> nogui`; Paper and Velocity share the Fill downloader in
`internal/agent/runtime/papermc` (retry with Range resume, checksum verify,
pre-placed jar wins). When no extension provides `minecraft.paper`, the
agent's compiled-in runtime is still used as the fallback.

## Controller extensions

A control-plane extension with `resource` blocks is a controller: the control
plane watches the declared kinds and calls the extension's gRPC service
(`territory.controller.v1.ControllerService`) for each change.

| RPC | Contract |
| --- | --- |
| `Describe` | Identity and capabilities, checked against the manifest exactly like a runtime extension: `name` must equal the manifest id, `capabilities` must equal the manifest's set, `host_api_version` must be `v1`. |
| `Reconcile` | Called once per object change with `kind`, `name`, `generation`, the complete object as JSON, and `deleted=true` for the removal observation (the object JSON is the last observed state, so a controller can name what it created). Answers ordered `writes`, an optional `message` that is logged, and `requeue` (retried after one second). |
| `Read`, `List`, `Watch` | Served by the host on the socket named by `TERRITORY_EXTENSION_HOST_SOCKET` (`ControllerHostService`). `Read`/`List` need `resources.read`; `Watch` needs `resources.watch`; the requested kind must be a `resource` block or `writes` entry in the manifest. `ReadRequest{kind,name}` returns `object_json` and `revision`; `ListRequest{kind,label_selector}` returns `objects_json` sorted by name; `WatchRequest{kind,label_selector,after_revision}` streams `WatchEvent{type,object_json,revision}` (`ADDED`/`MODIFIED`/`DELETED`). |

Each write is `{operation, object_json}`:

| Operation | Effect |
| --- | --- |
| `OPERATION_APPLY` | Create, or update the existing object under the same name (the host adopts the stored `resourceVersion` and retries an `AlreadyExists` race once). |
| `OPERATION_UPDATE_STATUS` | Write the object's status subresource; the spec is left alone. |
| `OPERATION_PATCH_METADATA` | Merge annotations/labels into the stored object; spec and generation stay unchanged, empty values remove keys. |
| `OPERATION_DELETE` | Delete the object unconditionally. |

Every write needs the `resources.write` grant, and its kind must be declared by
the manifest (a `resource` block or a `writes` entry); anything else is refused
with a logged message and no write. Writes are applied in order and the first
failure stops that answer. `Reconcile` is called one at a time per extension.
Controllers see the watched object in the `Reconcile` request and can fetch
other objects with `ControllerHostService.Read`/`List`/`Watch` within the
kinds their manifest declares. Refusals (missing grant, undeclared kind) are
logged on the control plane and returned as gRPC `PermissionDenied`.

### Example: ProxyGroup

`cmd/territory-extension-proxygroup` (built into
`dist/extensions/networking.proxy/0.1.0/` by `just extension-packages`) serves
`examples/extension-proxygroup.hcl` using `internal/controllerhost` and the
reconciler in `internal/proxygroup`. The manifest declares `resource` blocks
for both `ProxyGroup` and `Allocation` (so allocation status changes trigger a
reconcile), requires `resources.read` and `resources.write`, and lists
`Workload` in `writes`:

```console
$ trctl apply -f examples/resourcedefinition-proxygroup.hcl
$ trctl extension install networking.proxy --source dist/extensions/networking.proxy/0.1.0
$ trctl extension install minecraft.velocity --source dist/extensions/minecraft.velocity/0.1.0
$ trctl apply -f examples/proxygroup-tennismatch.hcl
$ trctl get workloads            # proxy-tennismatch + one Workload per member
```

The controller reads member allocations through `ControllerHostService`:
a member is a backend only while its Allocation is `Running`, its `Ready`
condition is `True` and `status.endpoint` is set. The Velocity backend map and
`try` order contain only ready members, using each allocation's
`status.endpoint` (`nodeAddress:port`), so proxy and members may live on
different nodes; a drained, unready or failed member leaves the backend list
and rejoins when ready. Workloads whose spec is unchanged are not rewritten;
a member removed from `members` has its owned Workload deleted on the next
reconcile.

| ProxyGroup change | The controller answers |
| --- | --- |
| Created or updated with members | One `APPLY` per member server: `<group>-<member>`, `runtime: minecraft.paper`, `server.version: 1.21.11`, port `base+1+i`, `motd: <member>`. Then the proxy `proxy-<group>`: `runtime: minecraft.velocity`, `server.version: 4.4.1`, port `base`, `motd: "<n> members"`, and the `minecraft.velocity` extension config `{backends: {<member>: "127.0.0.1:<port>"}, try: [<members>]}`. All carry an owner reference to the group and `network.proxyGroup: <group>`. |
| Empty members, duplicate or invalid member names, or a port that leaves no room for member ports | No write; a message naming the problem is logged. |
| Deleted | `DELETE` the proxy and every member Workload (the deletion carries the last observed object so the members can be named). |

`base` is the ProxyGroup's optional `port`, defaulting to `25565`, so member
servers listen on `25566`, `25567`, … Backend addresses use `127.0.0.1`: this
example assumes proxy and members share a host; cross-node addressing is not
part of 0.3. Removing a member from the list leaves its earlier Workload in
place until the group is deleted.

The example definition sets `owner_extension = "networking.proxy"`, so
uninstalling the extension is refused while the kind exists, and deleting the
definition is refused while any ProxyGroup object exists.

## Control-plane extensions

A package with `platform = "control-plane"` is started by the control plane
itself from its extensions store (`<extensions_dir>/<id>/<version>/`, sockets
in `<extensions_dir>/.run/`). The control plane's extension supervisor lists
and watches `Extension` objects:

| Situation | Behaviour |
| --- | --- |
| Installed or upgraded | The process starts from the version directory named by `spec.version`; `status.phase` becomes `Running` (condition `Ready`/`Running`, `observedGeneration` = the object's generation, message `pid N`). An upgrade stops the old process first. |
| Process exits or handshake fails | The host restarts it with backoff and `status` becomes `Degraded` with the reason in `conditions` (`HandshakeFailed`, `Exited`, ...). |
| Package missing on disk or `spec.manifest` invalid | `status` becomes `Degraded`, condition `Ready=False`, reason `StartFailed` or `Invalid`, message naming the cause. |
| Deleted or `platform` changed | The process is stopped and the status is left to the new owner. |

## Process contract

The host launches `<packageDir>/<entrypoint>` in its own process group with an
environment built from scratch:

| Variable | Value |
| --- | --- |
| `PATH` | the host's `PATH` |
| `JAVA_HOME` | the host's `JAVA_HOME` when set (so runtime extensions discover the same JDKs) |
| `TERRITORY_EXTENSION_ID`, `_VERSION` | manifest id and version |
| `TERRITORY_EXTENSION_DIR` | the version directory (absolute) |
| `TERRITORY_EXTENSION_SOCKET` | Unix socket path the extension must serve |
| `TERRITORY_EXTENSION_HOST_SOCKET` | Controller extensions only: Unix socket serving `territory.controller.v1.ControllerHostService` (`Read`/`List`/`Watch`) |
| `TERRITORY_EXTENSION_CAPABILITIES` | comma-separated `requires` grants |

Nothing else from the host environment is inherited. The extension serves
`territory.runtime.v1.RuntimeService` on that socket:

| RPC | Contract |
| --- | --- |
| `Describe` | Returns `name` (must equal the manifest id), `version`, `capabilities` (exact set of the manifest's `capabilities`) and `host_api_version` (`v1`). Called before anything else; a mismatch stops the process. |
| `Prepare` | Receives the allocation JSON, `work_dir`, and — only with `filesystem.artifact-cache` — `artifact_dir` and `runtime_dir`. Returns the command, working dir, env, `ready_address`, timeouts and artifacts. `dir` defaults to `work_dir`; `dir` and every artifact path must be absolute and inside a granted directory. |
| `Stop`, `Cleanup` | Receive the allocation JSON and `work_dir`; return when the runtime has done its part. |

A process that exits or fails its handshake is reported `Degraded` with a
reason and restarted with exponential backoff (500 ms base, 15 s cap, reset
after a minute of uptime). Cancelling the host stops the process (SIGTERM to
the group, then SIGKILL after the stop timeout) and removes the socket.

## Extension process isolation

By default an extension runs as the same user as the host process. On Linux
and other Unix systems, `extensions { run_as = "<user>" }` in `cluster.hcl`
(control-plane extensions) or `territory-agent --extension-run-as <user>`
(runtime extensions) runs the extension as an unprivileged account:

- The host resolves the account with `user.Lookup`; when the host runs as root
  and the account is missing it creates it with
  `useradd --system --no-create-home --shell /usr/sbin/nologin <user>`. A
  missing account the host cannot create fails startup with the user name and
  the `useradd`/removal command to run.
- The package directory and socket directory must be owned by that account.
  When the host runs as root it recursively `chown`s them; otherwise startup
  fails naming the directory, the current owner and the exact `chown -R
  <user>:<user> <dir>` command.
- The process is launched with `SysProcAttr.Credential` (uid/gid of the
  account), so it cannot read or write host-owned credentials or other
  extensions' files unless permissions allow it.
- Both sockets (the extension's service socket and, for controllers, the host
  read/list/watch socket) are set to mode `0600` and chowned to the account,
  so only the host and that extension can connect. On Windows `run_as` is
  unsupported and setting it refuses startup with an actionable message; the
  default remains the current user.
- The host's environment stays from-scratch (`PATH` plus
  `TERRITORY_EXTENSION_*`); the extension receives no host credentials.

Threat model: this isolates extensions from the control plane process and from
each other by operating-system user; it does not sandbox the extension from
resources readable by world (for example `/usr/bin`, `/etc`, or a world-readable
package directory), and a same-user or root compromise still reaches the
extension. Grants (`requires`/`writes`) remain the authority boundary for
storage access; `run_as` is defence in depth on top of them. The default in 1.0
is unchanged (current user) so existing installations keep working until they
opt in.

## Limitations in 1.3

- Default extension processes run as the host user; set `run_as` (Linux/Unix)
  for a separate unprivileged account.
- Packages may use subdirectories and are signed with a detached ed25519
  signature; strict signature enforcement is opt-in (`require_signature`).
- Extensions have no filesystem sandbox beyond the granted workload/cache
  directories; process user isolation is opt-in.
- Signing keys are managed locally (`trctl extension sign`); there is no key
  server or automatic key rotation.
