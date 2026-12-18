# Tutorial: run a dev cluster and apply a workload

In about ten minutes you will run a control plane, apply a workload written in
HCL, inspect it, change it, watch it live, and delete it.

You will not start a Minecraft server. The node agent is not implemented yet, so
the tutorial stops where the software does. Everything else is real: the same
API, storage and CLI a production cluster uses.

## Before you start

You need:

- Go 1.25 or newer (`go version`)
- [`just`](https://github.com/casey/just) (`just --version`)
- `curl`
- A terminal. On Windows, use PowerShell; the commands are identical.

You do not need etcd, a JDK or a Minecraft server.

## 1. Build the binaries

```console
$ just build
```

```console
$ ls bin
territory-agent  territory-server  trctl
```

On Windows the three files end in `.exe`.

## 2. Start a control plane

```console
$ ./bin/territory-server --dev
```

The server prints four lines and keeps running (timestamps trimmed):

```
level=WARN msg="using an in-memory store: cluster state is lost on restart" reason=--dev
level=INFO msg="controllers running" count=1
level=WARN msg="serving plaintext HTTP" addr=127.0.0.1:9443 reason="insecure mode"
level=INFO msg="api server listening" addr=127.0.0.1:9443 scheme=http version=v0.1.0-dev
```

`--dev` means: in-memory storage, plaintext HTTP on loopback. The warnings are
the point — this mode cannot be used for anything you want to keep.

Leave this terminal open. Run the rest of the tutorial in a second one.

## 3. Check it is alive

```console
$ curl -s http://127.0.0.1:9443/readyz
{"status":"ok"}
```

`/readyz` answers 200 only while the API server can reach its storage.

## 4. Apply a workload

The repository ships a complete workload in `examples/workload-paper.hcl`.

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 apply -f examples/workload-paper.hcl
workloads/survival created
```

The CLI sent that file to the API server, which validated it and stored it.

## 5. Look at it

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 get workloads
NAME      PHASE  READY  RUNTIME          VERSION  AGE
survival  -      0/1    minecraft.paper  1.21.11  0s
```

`PHASE` and `READY` are empty because no node exists to run the replica yet.
That is the missing agent, not a problem with your setup. Confirm it:

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 get nodes
No nodes found.
```

`describe` shows the fields the table hides:

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 describe workload survival
Name:         survival
Kind:         Workload
UID:          3849a2b550164608a132911814dab148
Created:      2026-12-14T13:10:06Z (12s ago)
Revision:     1
Generation:   1
Labels:       tier=game

Spec:
  {
    "runtime": "minecraft.paper",
    ...
```

`Revision` is the object's storage revision and `Generation` counts spec
changes. You will use both in the next two steps.

## 6. Change it

Save a copy of the example as `two.hcl` (use your editor's *Save As*, or
`cp`/`Copy-Item`), open it, and change `replicas = 1` to `replicas = 2`.

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 apply -f two.hcl
workloads/survival configured
```

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 get workloads
NAME      PHASE  READY  RUNTIME          VERSION  AGE
survival  -      0/2    minecraft.paper  1.21.11  1m
```

Applying the same file again is a no-op: the spec is unchanged, so
`Generation` does not move.

## 7. Watch it live

In a third terminal, stream events:

```console
$ curl -sN 'http://127.0.0.1:9443/apis/io.github.sodinq.territory/v1alpha1/workloads?watch=true'
```

Each line is one event. In the second terminal, change `two.hcl` again — for
example `motd = "territory tutorial"` — and apply it. The watch prints:

```
{"type":"MODIFIED","object":{"apiVersion":"io.github.sodinq.territory/v1alpha1","kind":"Workload","metadata":{"name":"survival",...
```

The event carries the whole object, not a diff. That is what makes reconnecting
safe: a client re-reads the object and is up to date.

Stop the watch with `Ctrl-C`. Stop the server with `Ctrl-C` in its terminal; the
in-memory store disappears with it.

## 8. Clean up

```console
$ ./bin/trctl --insecure --server http://127.0.0.1:9443 delete workload survival
workload "survival" deleted
```

```console
$ rm two.hcl
```

## What you did

- Ran a control plane with real API, storage layer, scheduler and controllers.
- Applied a workload from HCL; the API server assigned identity, validated it
  and stored it.
- Changed a spec and observed `Generation` move; re-applied an unchanged file
  and observed it not move.
- Streamed a watch and saw why events carry whole objects.
- Deleted the object.

## Where to go next

- Look up what you just typed: [CLI reference](reference/cli.md), [workload
  reference](reference/workload.md), [HTTP API](reference/http-api.md).
- Understand why spec and status are separate documents, and why the agent
  dials out: [Architecture](explanation/architecture.md).
- Run this against etcd and TLS instead of `--dev`: [cluster configuration
  reference](reference/cluster.md). Note that `trctl init` and `trctl join`,
  which write that configuration for you, are not implemented yet.
