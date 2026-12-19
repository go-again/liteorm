# Releases & changelog

LiteORM's release notes and version history live with the source, not in these docs. This page points you to the authoritative places and states the versioning and supported-Go policy, so what you read here never drifts from what was actually shipped.

## Where the release notes are

- **GitHub Releases** — the canonical, per-version changelog, with highlights and upgrade notes for each tagged release: [github.com/go-again/liteorm/releases](https://github.com/go-again/liteorm/releases).
- **pkg.go.dev version history** — every published module version, with the exact release dates and diffable docs: [pkg.go.dev/liteorm.org?tab=versions](https://pkg.go.dev/liteorm.org?tab=versions).

To pin or upgrade, use the standard Go tooling against those versions:

```sh
go get liteorm.org@latest        # newest release
go get liteorm.org@<tag>         # a specific release tag
```

The backend and tooling subpackages (`liteorm.org/dialect/postgres`, `liteorm.org/studio`, and so on) are separate modules with their own tags — check each on pkg.go.dev.

## Versioning policy

LiteORM follows [semantic versioning](https://semver.org). While the major version is zero the API is still settling: a minor release may include breaking changes, each called out in its release notes, and a patch release only fixes bugs. Once the major version is above zero, minor releases add features and patch releases fix bugs without breaking the public API, and a breaking change bumps the major version. Anything under an `internal/` path is exempt and may change at any time.

## Supported Go versions

LiteORM targets the two most recent Go releases; the authoritative minimum is pinned in each module's `go.mod`. This narrow, current window is deliberate — it lets the code use generics, `iter.Seq2`, and `log/slog` without compatibility shims. See [Supported Go versions](supported-go.md) for the rationale and upgrade guidance.

## See also

- [Supported Go versions](supported-go.md) — the two-release policy and why it exists.
- [Backends](backends.md) — the backends and their driver modules.
- Full API: [`liteorm.org`](https://pkg.go.dev/liteorm.org).
