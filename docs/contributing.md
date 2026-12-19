# Contributing

Read `CONTRIBUTING.md` at the repository root first: it covers commits, pull
requests, AI disclosure, and what you are responsible for when you submit a
change.

## Build and verify

```console
$ just build       # bin/territory-server, bin/territory-agent, bin/trctl
$ just test        # unit tests: no etcd, no network, no JVM
$ just verify      # gofmt check, go vet, tests - the same set CI runs
$ just test-etcd   # integration tests against a throwaway etcd container
$ just dist v0.1.0 # release archives and SHA256SUMS into ./dist
$ just extension-packages  # runtime extension packages into ./dist/extensions
```

The etcd integration tests live behind the `etcdtest` build tag; `just
test-etcd` starts a container for them, or point `ETCD_ENDPOINT` at any etcd.

CI (`.github/workflows/ci.yml`) runs `just verify`, `buf lint`, the proto drift
check and `just docs-build` (strict). The etcd integration tests are not run in
CI; run `just test-etcd` locally before touching the etcd store. Pushing a `v*`
tag runs `.github/workflows/release.yml`, which builds the archives with
`just dist <tag>` and publishes them with `SHA256SUMS` to the GitHub release.
Pushes to `main` that touch the docs, and manual `pages` runs, build the site
strictly and publish it to GitHub Pages at
<https://sodinq.github.io/territory/> through `.github/workflows/pages.yml`.

Without `just`, every recipe is a plain `go` command; the `justfile` is short
enough to read.

## Where code goes

| Path | Contents |
| --- | --- |
| `cmd/` | The three binaries. Argument parsing and wiring only. |
| `api/v1/` | Frozen canonical resource types. Separate Go module. |
| `api/v1alpha1/` | Deprecated view of v1 plus the hand-written conversion used by dual serving and migration. |
| `internal/api/` | HTTP surface: routing, encoding, auth, metrics. |
| `internal/resource/` | Typed access to storage; merges spec and status. |
| `internal/storage/` | Key layout, `Store` contract, etcd and in-memory implementations. |
| `internal/scheduler/` | Filters, scores, placement planning. |
| `internal/controller/` | Reconcile manager and controllers. |
| `internal/agent/` | Agent, supervisor, runtime contract, Paper runtime. |
| `internal/config/` | HCL parsing: cluster and workloads. |
| `internal/cli/`, `internal/client/` | `trctl` and the HTTP client it uses. |
| `proto/` | gRPC contracts. |
| `docs/` | This site. |

Dependencies point one way:

```
api  →  internal/storage  →  internal/resource  →  {api, scheduler, controller, agent}
                                                 →  {client, cli}
```

If you need an arrow that points the wrong way, add a narrow interface at the
consumer. `internal/storage.Store` and `internal/agent/runtime.Runtime` exist
for exactly that.

Never add a dependency to `go.mod` without a reason in the change description.
The current set is deliberate: etcd client, cobra, HCL, prometheus client.

## Adding a resource kind

1. `api/v1alpha1/<kind>.go`: types with `ObjectMeta`, `Spec`, `Status`.
2. Implement `Object`, `DeepCopy`/`DeepCopyObject` and `StatusCarrier`.
3. Register it in `api/v1alpha1/register.go` (`kinds` and `kindOrder`).
4. Add `Validate()`, discovery entries (`internal/api/discovery.go`) and
   CLI columns (`internal/cli/get.go`).
5. Document it in the reference: `docs/reference/objects.md`.

## Tests

- Table-driven, next to the code.
- No etcd, no network, no JVM in unit tests. Use `storage.NewMemStore()` and a
  fake `runtime.Downloader`.
- Test behaviour that could break, not getters.

## Documentation

The site uses four modes, and a page belongs to exactly one:

| Mode | Purpose | Rules |
| --- | --- | --- |
| [Tutorial](tutorial.md) | Teach by doing | One path, no alternatives, every command produces the output shown |
| [Reference](reference/index.md) | Look things up | Complete, terse, consistent tables; no teaching, no explanation |
| [Explanation](explanation/architecture.md) | Explain why | No step-by-step instructions |
| Contributing (this page) | Change the project | Task-oriented |

Consequences worth stating, because they are the usual failure:

- A tutorial that offers "or you can use TLS here" is now a how-to instead.
- A reference page that explains the reasoning is now an explanation; link to it
  instead.
- If the software cannot do something, the tutorial does not pretend it can.
  Cut the tutorial at the boundary and let [roadmap](explanation/roadmap.md)
  carry the rest.

The docs toolchain is pinned with uv (`pyproject.toml` and `uv.lock`; there is
no requirements.txt). `just docs` serves the site, `just docs-build` builds it
with `--strict`, which fails on a broken link or a page missing from the nav.
After editing `pyproject.toml`, run `just docs-lock` and commit `uv.lock`.
Behaviour changes and documentation changes belong in the same change.


## Changing the v1 API

`io.github.sodinq.territory/v1` is frozen. Before touching a kind or field:

1. Prefer a new optional field over changing an existing one; never rename or
   remove a v1 field, never make an optional field required, and keep JSON
   names stable. Unknown request fields stay refused with `422`.
2. Change the types in `api/v1`, update the `api/v1alpha1` alias/conversion
   arm where applicable, and regenerate golden snapshots deliberately with
   `UPDATE_GOLDEN=1 go test ./api/v1 -run TestGoldenV1JSON`; review the golden
   diff in the commit (the snapshot test in `just verify` fails on any change).
3. Add or update conversion fixtures under `api/v1alpha1/testdata/v0.3/` and
   round-trip tests when the stored shape moves; run `trctl upgrade
   --api-version v1` migration tests.
4. Update `docs/reference/` and the CHANGELOG, and mention breaking changes
   only in a major release with a migration note. `v1alpha1` is removed in the
   release after 1.0; the removal switch is `control_plane.legacy_v1alpha1`.
5. Run `just verify`, `just docs-build`, `just bench` (updates the performance
   page and checks the envelope) and `just verify-proto` after proto changes.
