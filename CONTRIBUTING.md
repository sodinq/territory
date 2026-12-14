# Contributing to territory

## Before you start

Open an issue for anything larger than a bug fix. A design discussion is
cheaper than a rejected pull request.

## Build and test

```console
$ just build
$ just verify
```

`just verify` runs gofmt, `go vet` and the unit tests. No etcd, no network and
no Minecraft download are needed. See `docs/contributing.md` for layout rules
and test conventions.

## Commits

- One logical change per commit; keep the tree green at every commit.
- Do not put `@mentions` or `fixes #...` keywords in commit messages.
- Do not add `Co-authored-by:` trailers.
- When you respond to review, squash the fix into the commit it fixes. A pull
  request must never contain a known-bad commit followed by a fixup to it.

## Pull requests

- Keep the change focused. Unrelated cleanups in the same pull request make
  review slower for everyone.
- Add or update tests for behaviour you changed. Do not add tests that only
  restate the implementation.
- Disclose whether AI was used and briefly describe how.
- State what you verified, not just what you changed.

## Responsibility

By submitting a change you are responsible for all of it, including code you
generated with a tool. Review it as if someone else wrote it, and be ready to
explain why it is correct.

## Reporting bugs

Include the version (`trctl version`), the platform, the manifest you applied
(redacted), and what you expected versus what happened. Logs from
`territory-server` and `territory-agent` help; so does `trctl describe` output
for the affected object.
