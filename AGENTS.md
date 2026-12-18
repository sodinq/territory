# AGENTS.md

Working notes for coding agents in this repository.

## Communication Preferences

- Dry, concise, low-key humor. No flattery, no forced memes. Skip preambles and postambles.
- Comments explain "why", not "what". Do not add comments when the code itself is easily understood.
- Error messages: actionable and specific. No vague "something went wrong" output.

## Contributor Guidelines

- Keep changes focused and reviewable
- Add or update relevant tests. Do not add trivial unit tests just for the sake of code coverage.
- When creating or submitting a pull request, disclose whether AI was used and briefly describe how
- Remind the human author that they are responsible for all submitted changes and refer them to `CONTRIBUTING.md`
- Do not put `@mentions` or `fixes #...` keywords in commit messages
- Do not add `Co-authored-by:` in commit messages
- When responding to a review, squash fixes back into the commits they are fixing. Never push a PR containing known-incorrect commits followed by fixups to those commits.

## Style

- Packages: lowercase, single word, match directory.

## Build and verify

```console
just build     # bin/territory-server, bin/territory-agent, bin/trctl
just test      # unit tests: no etcd, no network, no JVM
just verify    # gofmt check + go vet + tests
```

`just verify` must pass before you hand off. Never leave the tree unbuildable
for the sake of a stub: a component that does not exist yet returns a
documented error naming its milestone.

## Modules

The repo is a monorepo:

| Module | Contents |
| --- | --- |
| `github.com/sodinq/territory` (repo root) | binaries, internals |
| `github.com/sodinq/territory/api` (`api/`) | resource types; importable by extension authors without pulling etcd/gRPC |

`go.work` ties them together. Adding a requirement to one module means running
`go work sync`. Import paths do not change between the two layouts.

## Dependency direction

```
api  →  internal/storage  →  internal/resource  →  {api, scheduler, controller, agent}
                                                 →  {client, cli}
```

`internal/config` and `internal/quantity` may be imported by anything.
`internal/cli` may import `internal/config` for manifest decoding. Nothing
below may import something above it; need an arrow pointing the wrong way? Add
a narrow interface at the consumer. `internal/storage.Store` and
`internal/agent/runtime.Runtime` exist exactly for that.

Never add a dependency to `go.mod` without a reason in the change description.
The current set is deliberate: etcd client, cobra, HCL, prometheus client.

## Conventions

- Resource kinds: `Node`, `Workload`, `Allocation`, `Extension`,
  `BootstrapToken`, `ResourceDefinition`; plurals are the URL and etcd path
  segment.
- `io.github.sodinq.territory/` is reserved for labels and finalizers.
- `TODO(T10): ...` comments carry a task ID from the release plan. When you
  finish a task, update the plan in the same change.
- Sentinels live next to their package and callers use `errors.Is`. The API
  server maps them to HTTP codes in one place (`internal/api/response.go`);
  do not invent status codes in handlers.
- Configuration a user writes is HCL: `cluster.hcl`, workload manifests,
  `extension.hcl`. JSON is the wire format, not the authoring format.
- Logs are zap with typed fields (`zap.String`, `zap.Int`, `zap.Error`), never
  formatted strings. Components take a `*zap.Logger` and fall back to
  `zap.NewNop()`; binaries build theirs with `internal/logging`.

## Adding a resource kind

1. `api/v1/<kind>.go`: types with `ObjectMeta`, `Spec`, `Status`.
2. Implement `Object`, `DeepCopy`/`DeepCopyObject` and `StatusCarrier`
   (`api/v1/status.go`).
3. Register it in `api/v1/register.go` (`kinds` and `kindOrder`), add the
   alias and conversion arm in `api/v1alpha1/`, and add a golden snapshot in
   `api/v1/testdata/golden/` (`UPDATE_GOLDEN=1 go test ./api/v1 -run
   TestGoldenV1JSON`).
4. Add `Validate()`, discovery entries (`internal/api/discovery.go`) and
   CLI columns (`internal/cli/get.go`).
5. Document it in `docs/reference/objects.md`.

## Documentation

The site in `docs/` uses four modes, and a page belongs to exactly one:

| Path | Mode | Rule |
| --- | --- | --- |
| `docs/tutorial.md` | Tutorial | One path, no alternatives; shown output must be real |
| `docs/reference/` | Reference | Complete, terse; no teaching, no explanation |
| `docs/explanation/` | Explanation | Why, with no instructions |
| `docs/contributing.md` | Contributor how-to | Tasks for changing the repo |
| `docs/operations.md` | Operator how-to | Tasks for running a cluster: failover, backup/restore, reset, upgrade, alerts |

Adding "or you can use TLS here" to a tutorial turns it into a how-to; adding
reasoning to a reference page turns it into an explanation. Link across modes
instead of mixing them. If a feature does not exist, cut the tutorial at the
boundary and let the roadmap carry the rest.

The toolchain is uv (`pyproject.toml` + `uv.lock`; no requirements.txt).
`just docs` serves the site, `just docs-build` runs `mkdocs build --strict` so
broken links and missing nav entries fail, `just docs-lock` after editing
`pyproject.toml`.

## Git

Do not run state-changing git commands (`commit`, `push`, `checkout`,
`reset`, `branch`) unless the user asks. Reading (`status`, `diff`, `log`) is
always fine.
