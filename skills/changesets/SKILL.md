---
name: changesets
description: Use when capturing, applying, inverting, or concatenating SQLite changesets (the SESSION extension) for audit logs, one-way replication, or undo — the liteorm.org/dialect/sqlite/changeset package. SQLite backend only.
---

# SQLite changesets

Import `liteorm.org/dialect/sqlite/changeset`. A changeset is a compact binary (`[]byte`) diff of the rows a set of statements touched. Capture one, invert it, concatenate it, or apply it to another database with a Go conflict handler. Classic uses: audit logs, one-way replication, undo. SQLite-only — every function takes a `liteorm.Session` opened by `liteorm.org/dialect/sqlite`, or a remote quicSQL session (see the quicsql skill for what runs remotely).

## Capturing

`Capture` records every mutation a function makes to the listed tables and returns the serialized changeset. **The mutations MUST run against the session `Capture` hands back (`s`), not the outer handle** — it pins a dedicated connection so the recording and the writes share one physical connection. This is the #1 mistake.

```go
import "liteorm.org/dialect/sqlite/changeset"

cs, err := changeset.Capture(ctx, db, []string{"users", "orders"},
    func(ctx context.Context, s liteorm.Session) error {
        _, err := s.ExecContext(ctx, `UPDATE users SET name = ? WHERE id = ?`, "Ada", 1)
        return err // writes go through s, never db
    },
)
```

End a transaction you begin on `s` before returning: on a local database one left open is rolled back, and `Capture` returns an error and no changeset.

Pass a nil/empty table slice to record every table that has a primary key. `cs` is a `[]byte` — store it, ship it, or apply it elsewhere.

## Applying

```go
err := changeset.Apply(ctx, replica, cs) // no handler: any conflict aborts the whole apply
```

Resolve conflicts row by row with `WithConflictHandler(func(ConflictType) ConflictAction)`:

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

- Conflict types: `ConflictData` (update/delete found the row with different values), `ConflictNotFound` (update/delete found no row), `ConflictRowExists` (insert found the primary key taken), `ConflictConstraint` (UNIQUE/NOT NULL/CHECK violated), `ConflictForeignKey` (FK violations remain after the apply; `ActionOmit` keeps the changes).
- Actions: `ActionOmit` (skip), `ActionReplace` (overwrite; only for `ConflictData`/`ConflictRowExists`), `ActionAbort` (roll back the whole apply). Any other value aborts. Both types have `String()`.
- `WithTableFilter(func(table string) bool)` restricts which tables the changeset applies to.
- Over a remote quicSQL session, `Apply` takes no options: a conflict handler or table filter is an error there.

## Inverting & concatenating

```go
undo, err := changeset.Invert(ctx, db, cs) // applying undo reverses what cs did → an undo log
combined, err := changeset.Concat(ctx, db, csA, csB) // as if csB were recorded right after csA
```

## Pitfalls

- Writes inside `Capture` that don't use the handed-back session are silently **not recorded**.
- A table must have a PRIMARY KEY to be captured.
- SQLite-only: a session on Postgres, MySQL or SQL Server returns `sqlite.ErrUnsupportedBackend` before any statement runs. For change tracking across backends, use an observer (the observability skill) or hooks.

## Deeper

- API: https://pkg.go.dev/liteorm.org/dialect/sqlite/changeset. Guide: `docs/guides/sqlite-changeset.md`.
- Related: the observability skill (audit via the observer seam) and logging.
