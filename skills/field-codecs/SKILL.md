---
name: field-codecs
description: Use when a struct field must be transformed on the way to and from the database — JSON/gob columns, encrypting or compressing a field at rest — without changing its Go type. The codec:<name> tag + liteorm.org/codec.
---

# Field codecs

A field codec transparently encodes a field on write and decodes it on read, **without widening the field's Go type** and without wrapping every read/write. It lives in `liteorm.org/codec` and is attached by tag: `orm:"col,codec:<name>"` (or the gorm-compatible `gorm:"column:col;serializer:<name>"`). Codecs run in the shared scan layer, so the transform applies uniformly through BOTH the `orm` and `query` front-ends — no read path can return the raw (encoded) value by mistake.

Reach for a codec instead of a `sql.Scanner`/`driver.Valuer` when you do not want to change the field's type for a persistence concern (e.g. the field is a plain `[]byte` you want stored encrypted).

## Built-ins (always registered)

| Name | Column | Use |
| --- | --- | --- |
| `json` | TEXT | a struct/map/slice/array field as JSON (a struct, `*struct` or `[]struct` field with a codec is one column, never an association) |
| `text` | TEXT | a type with `MarshalText`/`UnmarshalText` (value or pointer receiver): `netip.Addr`, `net.IP`, key and ID types. Nil pointer (and nil slice/map) → NULL; a zero value stores its own text (`''` for `netip.Addr`), so use a pointer for "missing". Other types are a schema error |
| `gob` | BLOB | any gob-encodable value |
| `unixtime` | INTEGER | a `time.Time` as Unix seconds; zero `time.Time` ↔ `0`, nil or zero `*time.Time` → NULL |

```go
type Document struct {
	ID   int64          `orm:"id,pk"`
	Meta map[string]any `orm:"meta,codec:json"`
}
orm.AutoMigrate[Document](ctx, db) // `meta` provisioned as TEXT
orm.NewRepo[Document](db).Create(ctx, &Document{Meta: map[string]any{"k": "v"}})
```

A map field needs a codec everywhere; a slice (other than `[]byte` or structs) or fixed-size array (`[16]byte` included) needs one everywhere but Postgres, where it maps to a native array column (`[]string` → `TEXT[]`) or, for `[16]byte`, a `UUID` column; other byte arrays need a `type:` or a codec there too. A `netip.Addr`, `netip.Prefix` or `net.IPNet` also needs one (`codec:text`) everywhere but Postgres (`inet`/`cidr`). Without one every use of the model errors, naming the field, before any SQL runs.

The migrated column type follows the codec's storage (TEXT/BLOB/INTEGER), not the Go type — `AutoMigrate` handles it. On MySQL and SQL Server a text codec is `LONGTEXT`/`NVARCHAR(MAX)`; in a key, an index or a foreign key it is 255 characters of the encoded value unless `size:n`. An existing `VARCHAR(255)` stays (reported by `Diff` on MySQL). An explicit `type:` override wins.

## Custom codec (e.g. field encryption)

`codec.Func` builds a codec from two typed functions; register it once during `init`, before first query/migration. The stored type sets the column kind (`string`→TEXT, `[]byte`→BLOB, an integer type→INTEGER). A hand-written `codec.Codec` picks it by implementing `codec.StorageKinder` (`codec.StorageText`, `codec.StorageBlob`, `codec.StorageInteger`); without it the column is TEXT.

```go
func init() {
	codec.Register("secretbox", codec.Func(
		func(plain []byte) ([]byte, error) { return seal(key, plain) },
		func(stored []byte) ([]byte, error) { return open(key, stored) },
	))
}

type Secret struct {
	ID    int64  `orm:"id,pk"`
	Value []byte `orm:"value,codec:secretbox"` // []byte stays []byte; ciphertext at rest
}
```

Read/write `Secret.Value` as plaintext; the column holds ciphertext; both front-ends return plaintext.

## Pitfalls

- **Register before first use.** Register at `init`; an unregistered codec name fails `AutoMigrate` loudly, naming the field. Last registration for a name wins (override a built-in), for models already in use too; stored values and existing column types stay, so the replacement must decode what the old codec wrote.
- **JSON `null` is stored as NULL** by `codec:json` (a nil slice/map/interface, a `null` `json.RawMessage`), as gorm does, so `col IS NULL` finds it. It stays the text `null` in a `notnull` field, a key, or a field that can't hold NULL (a struct). A column that is NOT NULL in the database needs `notnull` in the tag, or a nil slice fails with `ErrNotNull`. Conditions compare with the text: use `IsNull()`, not `Eq(nil)`.
- **NULL preserved.** A nil-pointer field stores NULL (codec not invoked); a NULL column reads as nil into a pointer/slice/map/interface field and as invalid into a `sql.Null*`. Into any other field (a struct with `codec:json`, a `time.Time` with `codec:unixtime`) it is an error naming column and field: use a pointer, or `notnull` plus a `default:` holding an encoded value. A codec that gives NULL its own meaning implements `codec.NullDecoder` (`DecodeNull(dst any) error`); the built-ins don't. With `liteorm.WithNullAsZero(true)` such a field reads as its zero value.
- **On a primary key** a codec must be deterministic: `json`, `text`, `unixtime`, or your own that implements `codec.Deterministic` (`codec.MarkDeterministic(codec.Func(…))`); any other (`gob`, encryption with a nonce) is a schema error. Pass Go values to `Get`/`GetByKeys`. A foreign key to it needs the same `codec:`.
- **Inspect bytes at rest** by reading the column into a *different* struct whose field has no codec tag (e.g. `query.Raw[struct{ Value []byte }]`), which sees the stored/encoded value.
- A codec spans both front-ends and all typed read paths (orm reads, `query.Select`, `query.Pluck`/`Min`/`Max` with the field's type as `V`, `query.Raw[T]` into the model, RETURNING, eager loads).

## Deeper

- API: https://pkg.go.dev/liteorm.org/codec ; guide: docs/guides/field-codecs.md
- Whole-database at-rest encryption is separate (docs/guides/encryption.md) and composes with a codec.
