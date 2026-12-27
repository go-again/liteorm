# Field codecs

A field codec transparently transforms a struct field on its way to and from the database — JSON-encoding a map, gob-encoding a value, or encrypting and compressing a `[]byte` — **without changing the field's Go type** and without a wrapper around every read and write. You keep reading and writing `Secret.Value` as a plain `[]byte`; the bytes on disk are ciphertext.

A codec is attached by name with a struct tag and lives in `liteorm.org/codec`. Because codecs run in LiteORM's shared scan layer, the transform applies uniformly through **both** front-ends: a column written through the `orm` repository and read back through the `query` builder (or the reverse) is encoded and decoded the same way. This is the difference from a `sql.Scanner`/`driver.Valuer`, which forces you to widen the field into a custom type — a codec leaves the field a `[]byte`, a `map`, or a `time.Time`.

## Attach a codec

Tag the field with `codec:<name>`. The built-in codecs `json`, `text`, `gob` and `unixtime` are always available; importing nothing extra is required.

```go
import (
	"liteorm.org/orm"
)

type Document struct {
	ID   int64          `orm:"id,pk"`
	Meta map[string]any `orm:"meta,codec:json"` // stored as JSON text
}

orm.AutoMigrate[Document](ctx, db)              // `meta` is provisioned as TEXT
repo := orm.NewRepo[Document](db)
repo.Create(ctx, &Document{Meta: map[string]any{"k": "v"}}) // marshaled on write
got, _ := repo.Get(ctx, 1)                                  // unmarshaled on read
```

The column type follows the codec's storage, not the Go field's type: `json` and `text` store **TEXT**, `gob` stores **BLOB**, `unixtime` stores **INTEGER**. `AutoMigrate` provisions the column accordingly, so you never hand-write the column type. An explicit `type:` override still wins if you give one.

MySQL, MariaDB and SQL Server need to know how long a text can be. A codec's text has no limit there (`LONGTEXT`, `NVARCHAR(MAX)`), unless the field has a `size:`, which counts the characters of the encoded value. A key, a column of an index and one that refers to a key can't be without a limit on these servers, and hold 255 characters when no `size:` says otherwise. A table that exists keeps its columns: a `VARCHAR(255)` made for such a field goes on refusing what is longer, and [`Diff`](migrations.md) reports it on MySQL and MariaDB. A `default:` on a `LONGTEXT` column needs MySQL 8.0.13 or later.

| Built-in | Stores | For |
| --- | --- | --- |
| `json` | TEXT | a struct, map, or slice field as JSON; [nothing](#null-in-a-json-column) is NULL |
| `text` | TEXT | a type with the methods `MarshalText` and `UnmarshalText`, such as a `netip.Addr`, [as that text](#types-with-a-text-form) |
| `gob` | BLOB | any gob-encodable Go value |
| `unixtime` | INTEGER | a `time.Time` as Unix seconds; the zero `time.Time` is stored as `0` and `0` reads back as the zero time, and a nil or zero `*time.Time` is NULL |

A field with a codec is one column whatever its Go type: a struct, `*struct` or `[]struct` field tagged `codec:json` (or `gorm:"serializer:json"`) is stored as JSON in its own column, never taken for an association. Without a codec, a map has no column to go to on any backend, and neither has a struct that its tag makes a column (`db:"at"`, `orm:",notnull"`) but whose type implements neither `sql.Scanner` nor `driver.Valuer`; a struct field whose tag says nothing about a column is an [association](declaring-models.md#struct-fields-column-or-association). A fixed-size array, or a slice other than `[]byte` or a slice of structs, has only a Postgres array or `uuid` column, and a `netip.Addr`, `netip.Prefix` or `net.IPNet` only a Postgres [network-address column](postgres.md#network-address-fields). Everywhere else every use of the model returns an error naming the field: give it a codec, or skip it with `orm:"-"`.

A codec naming a name that is not registered is an error, never a silent fallback to the raw value: the model's schema fails to resolve, so every orm call on it (`AutoMigrate`, the `Repo` verbs) returns an error naming the field, and a `query` read or write that touches the field returns an error naming the codec.

### NULL in a JSON column

A nil slice, map or interface has the JSON `null`, and so have a `json.RawMessage` that is nil or `null` and a type whose `MarshalJSON` returns it. Every write stores such a value as `NULL`, as it does a nil pointer, so `tags IS NULL` and `query.Col[[]string]("tags").IsNull()` find the rows without a list. It stays the text `null` where no `NULL` can go: in a `notnull` field, in a primary key, and in a field that couldn't read a `NULL` back, such as a struct. An empty slice is `[]`, not `NULL`.

A column that is `NOT NULL` in the database needs `notnull` on its field too, or the insert of a nil slice is an `ErrNotNull`.

A condition compares with the text: `Eq(nil)` finds the rows that hold `null`, and `Ne(nil)` and `NotIn(nil, …)` leave them out. `NULL` is neither equal nor unequal to anything, so use `IsNull` and `IsNotNull` for it.

`NULL` and `null` read alike, except into a `json.RawMessage`, which gets the `null` it was stored as. To change rows that hold the text, whoever wrote them:

```sql
UPDATE documents SET meta = NULL WHERE meta = 'null'
```

For a column of the type `jsonb` or `json` the condition is `meta = 'null'::jsonb` or `meta::text = 'null'` on Postgres, and `JSON_TYPE(meta) = 'NULL'` on MySQL.

### Types with a text form

`codec:text` stores what the `MarshalText` of the field's type returns and reads it back with `UnmarshalText`. It fits `netip.Addr` and `netip.Prefix`, `net.IP`, `big.Int`, and the key and ID types of many libraries; the methods may be those of the type or of a pointer to it. A type without them is a schema error that names the field and the missing method, and so is an interface, and a slice or map of such values: those are for `codec:json`.

```go
type Node struct {
	ID       key.NodePublic `orm:"id,pk,codec:text"` // a type of your own or of a library
	Addr     netip.Addr     `orm:"addr,codec:text"`
	Fallback *netip.Addr    `orm:"fallback,codec:text"`
}

node, err := repo.Get(ctx, id)
rows, err := repo.Filter(query.Col[netip.Addr]("addr").In(a, b)).Find(ctx)
```

A nil pointer is `NULL`. The zero value of a type is whatever text the type makes of it, which for a `netip.Addr` is the empty text, and an empty text read from the database is given to `UnmarshalText`, which for a `netip.Addr` makes the zero value and for a type that takes no empty text is an error. A column with a unique index therefore holds one row with the zero value and any number with a nil pointer, so use a pointer for an address that may be missing. A nil slice or map, such as a nil `net.IP`, is `NULL` as well, except in a `notnull` field or a key.

The text sorts as text: `100.64.0.10` comes before `100.64.0.9` in an `ORDER BY`, and `Gt` and the other comparisons for order are an error.

## Write your own

A custom codec is two typed functions — `codec.Func` builds the `codec.Codec` for you, with no `any`-typed assertions on your side. Register it once during `init`, before the first query or migration, and reference it by name from the tag. `Func` infers the column type from the stored type: a `string` result stores as TEXT, a `[]byte` result as BLOB.

The motivating case is encryption at the persistence boundary — the field stays `[]byte`, the column holds ciphertext:

```go
import "liteorm.org/codec"

func init() {
	codec.Register("secretbox", codec.Func(
		func(plain []byte) ([]byte, error) { return seal(key, plain) },   // encode → stored
		func(stored []byte) ([]byte, error) { return open(key, stored) }, // stored → decode
	))
}

type Secret struct {
	ID    int64  `orm:"id,pk"`
	Name  string `orm:"name,unique"`
	Value []byte `orm:"value,codec:secretbox"` // BLOB; ciphertext at rest
}
```

Now application code reads and writes `Secret.Value` as plaintext bytes, the encryption boundary lives entirely in the persistence layer, and a read through *either* front-end returns plaintext — there is no path that hands back ciphertext by mistake. The same shape fits compression, a domain encoding, or any reversible transform.

A codec written as its own type implements `codec.Codec`, and `codec.StorageKinder` to choose its column type: `StorageKind()` returns `codec.StorageText` (the default), `codec.StorageBlob` or `codec.StorageInteger`. Implement `codec.NullDecoder` as well when `NULL` has a meaning of its own, such as a default: `DecodeNull(dst)` then sets the field for a `NULL` column, whatever the field's type.

## Codecs on keys

A row is found by encoding its key again and comparing that with what is stored, so a primary key can have a codec only when the codec encodes a value the same way every time. A codec says so by implementing `codec.Deterministic`. Of the built-in codecs `json`, `text` and `unixtime` do, and `gob`, which writes a map in random order, doesn't. A codec that doesn't implement it is a schema error on a primary key. For one made with `codec.Func`, `codec.MarkDeterministic` says it:

```go
codec.Register("slug", codec.MarkDeterministic(codec.Func(encodeSlug, decodeSlug)))

type Credential struct {
	ID     []byte `orm:"id,pk,size:255,codec:json"` // what gorm:"primaryKey;serializer:json" stores
	UserID int64
	Scopes []CredentialScope
}

type CredentialScope struct {
	ID           int64
	CredentialID []byte `orm:"credential_id,size:255,codec:json"` // the same codec as the key
	Name         string
}
```

Nothing checks the claim, and a wrong one makes rows impossible to find. An encryption with a random nonce must not make it.

- You pass the Go value everywhere: `repo.Get(ctx, []byte("abc"))`, `GetByKeys`, `Update`, `Delete`, `Save` and the upserts encode it. A map finds its row whatever the order of its keys, since `json` sorts them. Two values that are equal to your program but encode differently, such as one time in two zones or a nil and an empty slice, are two keys.
- A foreign key that refers to such a key needs the same codec, and a schema error says so when it is missing. The join table of a many-to-many relation stores both keys encoded, with no field to declare.
- A relation that is loaded by a foreign key with a codec that doesn't say it is deterministic, such as a has-many whose children encrypt it, returns an error instead of finding nothing.
- The database can't generate such a key: an integer key with a codec is not auto-increment, and `autoincrement` on it is a schema error.
- On MySQL, MariaDB and SQL Server the key column of a codec that stores text holds 255 characters unless `size:` says otherwise, and that is the encoded value's length: a key that encodes longer is an error. The column of one that stores bytes has no limit, and needs a `size:` to be a key there.

## Coming from gorm

LiteORM reads gorm's `serializer:` tag key as an alias for `codec:`, and `json` and `gob` store what gorm's serializers of those names store — so a `gorm:"serializer:json"` field works unchanged, no tag rewrite required. `unixtime` works the other way round: gorm's keeps an integer field in a time column, LiteORM's a `time.Time` field in an integer column. A field gorm wrote with `serializer:unixtime`, an `int64` say, is therefore an error of the schema, before any SQL runs. Make it a `time.Time` without a serializer, which reads and writes the same column; keep `unixtime` only for a column that holds integers. gorm has no `text` serializer: an app that registered one of its own for `MarshalText` types can drop it for `codec:text` or keep the tag, if its serializer stored the same text.

```go
type Post struct {
	ID   int64    `gorm:"column:id;primaryKey"`
	Tags []string `gorm:"column:tags;serializer:json"` // works as-is
}
```

## Notes

- **Register before first use.** Register codecs at `init` or early in startup, before the first query or `AutoMigrate`. The last registration for a name wins, so you can override a built-in, and it takes effect for models already in use from the next statement on. Values already stored stay as the earlier codec wrote them, so the replacement must be able to decode them, and a column `AutoMigrate` already created keeps its type. A call made before a codec is registered fails, and the failure is not cached: once the codec is registered, the model resolves and its field uses it.
- **NULL is preserved.** A nil-pointer field stores `NULL` rather than an encoded zero, a JSON `null` does [too](#null-in-a-json-column), and a `NULL` column reads as nil into a pointer, slice, map or interface field and as the invalid value into a `sql.Null` type — the codec is not invoked for either. Into any other field, such as a struct with `codec:json` or a `time.Time` with `codec:unixtime`, a `NULL` is an error naming the column and the field, as it is [without a codec](declaring-models.md#a-struct-is-a-table), so "unknown" is never mistaken for a zero value. Use a pointer, give the field `notnull` and a `default:` holding an encoded value (`default:'{}'`), or implement `codec.NullDecoder`. The built-in codecs don't implement it. With [`liteorm.WithNullAsZero`](../reference/configuration.md#withnullaszero) the field is set to its zero value instead, also when a `DecodeNull` returns an error.
- **Keys need a deterministic codec.** See [codecs on keys](#codecs-on-keys).
- **`gob` trusts its input.** `encoding/gob` is not hardened against adversarial input, so use the `gob` codec only on columns that your own code writes; for data anyone else can write, use `json` or your own codec.
- **Assignments and filters are encoded.** `query.Col[V]("meta").To(v)` in an `Update` stores what an insert of `v` stores. In a filter `Eq`, `Ne`, `In` and `NotIn` compare the column with the encoded value, so they are useful for a [deterministic](#codecs-on-keys) codec (`json`, `text`, `unixtime`) and match nothing for one that doesn't (encryption with a random nonce, `gob` on a map). `Gt`, `Ge`, `Lt` and `Le` work for a codec that stores integers, such as `unixtime`, and are an error before any SQL runs for the others, whose encoded form doesn't sort as the values do. `Like`, `Contains` and the other pattern operators match the stored text. A value compared with a column of a joined table is bound as it is, since the model says nothing about that table: pass the stored form there.
- **Reads are decoded everywhere.** Every typed read path decodes — `orm` repository reads, `query.Select`, `query.Raw[T]` into the model type, `RETURNING` read-backs, and eager-loaded rows. `query.Pluck`, `Min` and `Max` decode into a `V` that can hold the field's value (the field's type, a pointer to it, a `sql.Null` of it) and [read the stored form](query-streaming.md#pluck-a-single-column) into any other. A raw read into a *different* struct whose field has no codec tag sees the stored (encoded) value, which is how you inspect the bytes at rest.

## See also

- [ORM models](orm.md) and [the query builder](query.md) — the two front-ends a codec spans.
- [At-rest encryption](encryption.md) encrypts the *whole* database file; a codec encrypts *one column* (and they compose).
- [Large objects](large-objects.md) — for binary content too big to hold in memory, stream it as a LOB instead of codec-compressing a `[]byte` column. [Which SQLite feature?](sqlite-features.md) untangles the choice.
- API reference: [pkg.go.dev/liteorm.org/codec](https://pkg.go.dev/liteorm.org/codec).
