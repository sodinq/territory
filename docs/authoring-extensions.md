# Authoring extensions

How to build an extension package for territory: a runtime that launches
Minecraft servers, or a controller that watches a kind and writes objects. The
field-by-field reference is on [Extensions](reference/extensions.md); this page
is the task walkthrough.

Prerequisites: the Go toolchain, `just`, and a cluster reached with `trctl`
(`docs/tutorial.md` sets one up).

## Package layout

An extension package is a directory holding `extension.hcl` and the files it
names; files may be flat or nested in subdirectories. `just extension-packages`
shows the shape:

```console
$ just extension-packages
packaged minecraft.paper 0.1.0 -> dist/extensions/minecraft.paper/0.1.0
packaged minecraft.vanilla 0.1.0 -> dist/extensions/minecraft.vanilla/0.1.0
packaged networking.proxy 0.1.0 -> dist/extensions/networking.proxy/0.1.0
```

Each directory holds `extension.hcl` and an entrypoint binary. Files may live
in subdirectories (portable slash-separated relative paths; hidden, `..`,
backslash, colon and NUL segments are refused), and `entrypoint` is a relative
package path to one regular file. Package files can be signed with
`trctl extension sign <dir> --key <private-key.pem>`; see
[Extensions](reference/extensions.md#signing-and-trusted-keys).

## 1. Write a runtime extension

A runtime implements `internal/agent/runtime.Runtime`:

```go
type Runtime interface {
	Name() string
	Version() string
	Prepare(ctx context.Context, req PrepareRequest) (*LaunchSpec, error)
	Stop(ctx context.Context, req StopRequest) error
	Cleanup(ctx context.Context, req CleanupRequest) error
}
```

`Prepare` receives the allocation plus the directories the host grants it
(`WorkDir`, and `ArtifactDir`/`RuntimeDir` only with
`filesystem.artifact-cache`) and returns the command to run:

```go
return &runtime.LaunchSpec{
	Command:      []string{javaPath, "-Xmx", "2G", "-jar", jarPath, "nogui"},
	Dir:          req.WorkDir,                  // absolute, inside a granted dir
	Env:          []string{"PATH=/usr/bin"},    // complete child environment
	ReadyAddress: "127.0.0.1:25565",
	ReadyTimeout: 5 * time.Minute,
	StopTimeout:  30 * time.Second,
	Artifacts:    []runtime.Artifact{{Path: jarPath, SHA256: checksum}},
}, nil
```

Then serve it on the socket the host hands over — `runtimehost` is the whole
wire side:

```go
func main() {
	rt := &myRuntime{}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runtimehost.Serve(ctx, rt, runtimehost.Options{
		Capabilities: []string{"runtime.minecraft.fabric"},
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
```

What the host checks, and what it will not do for you:

| Rule | Why |
| --- | --- |
| `Describe.name` must equal the manifest id, `Describe.capabilities` must equal the manifest's `capabilities` set, `host_api_version` must be `v1`. | The handshake refuses a binary that is not the package the operator installed. |
| `Prepare` must be idempotent. | A retry after a partial failure may not corrupt an existing world. |
| `LaunchSpec.Dir` and every `Artifact.Path` must be absolute and inside `WorkDir` (or `ArtifactDir`/`RuntimeDir` with the cache grant). | A runtime cannot make the supervisor run outside the directories it was handed. |
| Without `filesystem.workload-dirs` in `requires`, `Prepare`/`Stop`/`Cleanup` are refused. | Grants are the manifest's `requires` list; an operator grants by installing. |
| Do not read the host environment or expect a fixed working directory. | The extension is launched with `PATH` and `TERRITORY_EXTENSION_*` only; use `req.WorkDir` and the grant dirs. |

The process is restarted with exponential backoff when it exits, and stopped
with SIGTERM to its process group followed by SIGKILL after `StopTimeout`.
Host transitions are reported in `Extension.status` (see
[Extensions](reference/extensions.md#status-writeback)).

## 2. Write a controller extension

A controller declares the kinds it watches with `resource` blocks and the extra
kinds it may write with `writes`:

```hcl
extension "networking.fabric" {
  version      = "0.1.0"
  platform     = "control-plane"
  entrypoint   = "fabric-controller"
  capabilities = ["controller.fabric"]
  requires     = ["resources.read", "resources.write"]
  writes       = ["Workload"]

  resource {
    group   = "networking.io.github.sodinq.territory"
    version = "v1"
    kind    = "FabricGroup"
    plural  = "fabricgroups"
    scope   = "Cluster"
  }
}
```

The reconciler is a plain function — it sees one object and answers the writes
it wants:

```go
func Reconcile(ctx context.Context, object controllerhost.Object) (controllerhost.Result, error) {
	if object.Deleted {
		body, _ := json.Marshal(map[string]any{
			"apiVersion": v1.GroupVersion,
			"kind":       v1.KindWorkload,
			"metadata":   map[string]any{"name": "fabric-" + object.Name},
		})
		return controllerhost.Result{Writes: []controllerhost.Write{{
			Operation: controllerhost.OperationDelete, Object: body,
		}}}, nil
	}
	// ...build the Workload from object.Raw (the complete object as JSON)
	return controllerhost.Result{Writes: []controllerhost.Write{{
		Operation: controllerhost.OperationApply, Object: workload,
	}}}, nil
}
```

```go
identity := controllerhost.Identity{
	Name:         "networking.fabric",
	Version:      "0.1.0",
	Capabilities: []string{"controller.fabric"},
}
if err := controllerhost.Serve(ctx, identity, Reconcile, controllerhost.Options{}); err != nil { ... }
```

| Rule | Why |
| --- | --- |
| Writes need `resources.write` in `requires`, and the write's kind must be in the manifest's `resource` blocks or `writes`. | Anything else is refused and logged; nothing reaches storage. |
| `Reconcile` is called one at a time, with the object as JSON, or `deleted=true` and no object bytes. | No locking needed in the reconciler. |
| Answer `APPLY` for create-or-update, `UPDATE_STATUS` for status only, `PATCH_METADATA` to merge annotations/labels without touching spec or generation, `DELETE` to remove. | The host adopts the stored `resourceVersion`; the first failing write stops that answer. |
| Return `Requeue: true` to be called again for the same object after a second. | For dependencies that are not ready yet. |
| Return `Message` to explain why nothing was written. | It is logged on the control plane (for example an empty group). |
| Reads need `resources.read` (`List`, `Read`) or `resources.watch` (`Watch`) in `requires`, and the kind must be a `resource` block or `writes` entry. | Nothing outside the manifest's kinds is visible; refusals are logged and returned as `PermissionDenied`. |

A reconciler that needs objects besides the one in hand opens the host socket
from `TERRITORY_EXTENSION_HOST_SOCKET`:

```go
host, err := controllerhost.OpenHost()
if err != nil {
	return controllerhost.Result{}, err
}
defer host.Close()

members, err := host.List(ctx, "Workload", "io.github.sodinq.territory/proxyGroup=tennismatch")
if err != nil {
	return controllerhost.Result{}, err
}
_, revision, err := host.Read(ctx, "ProxyGroup", object.Name)
if err != nil {
	return controllerhost.Result{}, err
}
err = host.Watch(ctx, "Workload", "app=pvp", revision, func(event controllerhost.WatchEvent) error {
	// event.Type is ADDED, MODIFIED or DELETED; event.Object is the object JSON.
	return nil
})
```

The worked example is `internal/proxygroup` and
`cmd/territory-extension-proxygroup`, packaged from
`examples/extension-proxygroup.hcl`; the control-plane side lives in
`internal/host/controller.go` and `internal/host/read.go`.

## 3. Package and install

```console
$ just extension-packages
$ trctl extension install minecraft.vanilla --source dist/extensions/minecraft.vanilla/0.1.0
extension/minecraft.vanilla installed (0.1.0)
$ trctl extension list
NAME                 VERSION  PLATFORM  PHASE      AGE
minecraft.vanilla    0.1.0    Agent     Installed  3s
```

- `platform = "agent"` packages are downloaded by every agent, installed under
  `<data-dir>/extensions/<id>/<version>/` and started; the runtime supersedes a
  compiled-in runtime with the same id.
- `platform = "control-plane"` packages are started by the control plane;
  install and status appear in `trctl extension list` (`Running` with a pid
  once the handshake passes).
- Bump `version` in `extension.hcl` and run `trctl extension upgrade <id>
  --source <dir>`; the previous version directory is kept, and installing the
  older version again rolls back.
- `trctl extension uninstall <id>` is refused while a workload uses the
  extension or a `ResourceDefinition` names it as `owner_extension`.

## 4. Test locally

- **Reconciler logic**: call your `Reconcile` directly with a
  `controllerhost.Object` — `internal/proxygroup/proxygroup_test.go` does this
  with no cluster at all.
- **Wire protocol**: `internal/runtimehost` and `internal/controllerhost` tests
  start the server on a temporary Unix socket and call it with the generated
  gRPC client.
- **Under the real host**: the test binary can double as an extension —
  `TestMain` checks `TERRITORY_EXTENSION_SOCKET`, serves the extension, and the
  test drives `host.Host` / `host.ControlPlane` (see
  `internal/host/host_test.go`, `internal/host/plane_test.go`,
  `internal/e2e/extension_sync_test.go`).

Run `just verify` before handing an extension change in.
