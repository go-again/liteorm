# SQLite changesets

The `liteorm.org/dialect/sqlite/changeset` package exposes SQLite's SESSION extension through LiteORM. A changeset is a compact binary diff of the rows a set of statements touched. You can capture one on a database, invert it, concatenate it with another, and apply it to a different database with a Go conflict handler. The classic uses are audit logs, one-way replication, and undo.

Like the search package, this is SQLite-only and capability-gated: every function takes a `liteorm.Session` opened by `liteorm.org/dialect/sqlite`, or a remote SQLite session. A session on Postgres, MySQL or SQL Server is refused with `sqlite.ErrUnsupportedBackend` before any statement runs.

## Capturing changes

`changeset.Capture` records every mutation a function makes to the listed tables and returns the serialized changeset. It pins a dedicated connection so the recording session and the mutations share one physical connection — so the mutations inside the function **must run against the session `Capture` hands back**, not the original handle.

```go
import "liteorm.org/dialect/sqlite/changeset"

cs, err := changeset.Capture(ctx, db, []string{"users", "orders"},
	func(ctx context.Context, s liteorm.Session) error {
		// Mutations MUST use s — the pinned session — to be recorded.
		_, err := s.ExecContext(ctx, `UPDATE users SET name = ? WHERE id = ?`, "Ada", 1)
		return err
	},
)
```

On a local database, rows the function leaves open are closed when it returns, and a transaction it leaves open is rolled back: `Capture` then returns an error and no changeset.

Pass an empty (or nil) table slice to record every table that has a primary key. The returned `cs` is a `[]byte` you can store, send over a wire, or apply elsewhere.

## Applying a changeset

`changeset.Apply` replays a captured changeset onto another database — the same one, or a replica:

```go
err := changeset.Apply(ctx, replica, cs)
```

With no conflict handler, any conflict aborts the whole apply. To resolve conflicts row by row, pass `changeset.WithConflictHandler`. It receives the conflict type and returns an action:

```go
err := changeset.Apply(ctx, replica, cs,
	changeset.WithConflictHandler(func(t changeset.ConflictType) changeset.ConflictAction {
		switch t {
		case changeset.ConflictNotFound:
			return changeset.ActionOmit    // skip this change
		case changeset.ConflictData:
			return changeset.ActionReplace // overwrite the target row
		default:
			return changeset.ActionAbort   // abort the whole apply
		}
	}),
)
```

The conflict types are:

- `ConflictData`: an update or delete found the row, but its current values differ from the ones the change expects.
- `ConflictNotFound`: an update or delete found no row with the change's primary key.
- `ConflictRowExists`: an insert found a row with the change's primary key already present.
- `ConflictConstraint`: the change violated a `UNIQUE`, `NOT NULL` or `CHECK` constraint.
- `ConflictForeignKey`: once every change was applied, foreign-key violations remain; `ActionOmit` keeps the changes anyway, any other action rolls them back.

The actions are `ActionOmit` (skip the change and continue), `ActionReplace` (write the change over the conflicting row; valid only for `ConflictData` and `ConflictRowExists`) and `ActionAbort` (roll back the whole apply, which returns an error). A value outside these aborts too. Both types print as their names (`not-found`, `replace` …). `changeset.WithTableFilter` restricts which tables a changeset applies to.

## Inverting, concatenating

`changeset.Invert` reverses a changeset — applying the result undoes the original, which makes it an undo log:

```go
undo, err := changeset.Invert(ctx, db, cs)
// applying undo reverses what cs did
err = changeset.Apply(ctx, db, undo)
```

`changeset.Concat` joins two changesets into one, as if the second were recorded immediately after the first:

```go
combined, err := changeset.Concat(ctx, db, csA, csB)
```

## Use cases

- **Audit log** — capture every mutation of a request, store the changeset; the binary diff is a precise record of what changed.
- **One-way replication** — capture on a primary, ship the changeset, apply on a replica with a conflict handler for divergence.
- **Undo** — keep the inverted changeset; apply it to roll a transaction's effect back later.

## See also

- [SQLite search](sqlite-search.md) — the other SQLite-only extension.
- [Remote SQLite (quicSQL)](quicsql.md#remote-feature-scope) — which changeset calls work over a remote database.
- [Backends reference](../reference/backends.md) — the SQLite backend.
- Full API: [`liteorm.org/dialect/sqlite/changeset`](https://pkg.go.dev/liteorm.org/dialect/sqlite/changeset).
