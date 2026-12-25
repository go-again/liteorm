package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type bzDigest []byte

// bzUser has a sized binary column of every kind beside those without a length.
type bzUser struct {
	Key     []byte           `orm:"user_key,pk,size:16"`
	Digest  bzDigest         `orm:"digest,size:32,uniqueindex:ux_bz_digest"`
	Alias   bzDigest         `gorm:"column:alias;size:20;index:ix_bz_alias"`
	Maybe   sql.Null[[]byte] `orm:"maybe,size:21"`
	Pointer *[]byte          `orm:"pointer,size:22"`
	Encoded map[string]int   `orm:"encoded,size:300,codec:gob"`
	Picture []byte           `orm:"picture,size:70000"`
	Plain   []byte           `orm:"plain"`
	Max     []byte           `orm:"max_col,size:max"`
	Posts   []bzPost         `orm:"fk:user_key"`
	Groups  []bzGroup        `orm:"many2many:bz_user_groups,joinforeignkey:user_key,joinreferences:group_code"`
}

type bzPost struct {
	ID      int64
	UserKey []byte  `orm:"user_key,size:16"`
	User    *bzUser `orm:"fk:user_key,constraint:fk"`
}

type bzGroup struct {
	Code []byte `gorm:"primaryKey;size:12"`
}

func (bzUser) TableName() string  { return "bz_users" }
func (bzPost) TableName() string  { return "bz_posts" }
func (bzGroup) TableName() string { return "bz_groups" }

// bzUserOf is a user without posts and groups. SQL Server refuses a NULL for the two
// nullable fields, whose Go type the driver doesn't tell it.
func bzUserOf(key, digest []byte) *bzUser {
	none := []byte{}
	return &bzUser{Key: key, Digest: digest, Maybe: sql.Null[[]byte]{V: none, Valid: true}, Pointer: &none}
}

// bzTypes returns the column types of table, by column, with their lengths.
func bzTypes(t *testing.T, b liveDB, table string) map[string]string {
	t.Helper()
	cols, err := orm.IntrospectColumnsFull(context.Background(), b.db, table)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cols {
		got[c.Name] = strings.ToLower(c.Type)
		if b.id == conformance.BackendMSSQL && c.Type == "varbinary" {
			n, err := query.Raw[int](context.Background(), b.db, "SELECT max_length FROM sys.columns WHERE object_id = OBJECT_ID(@p1) AND name = @p2", table, c.Name)
			if err != nil {
				t.Fatal(err)
			}
			got[c.Name] += "(" + strconv.Itoa(n[0]) + ")"
		}
	}
	return got
}

// bzWant is the type that a binary column of n bytes has on b; 0 is no size.
func bzWant(b liveDB, n int) string {
	switch b.id {
	case conformance.BackendSQLite:
		return "blob"
	case conformance.BackendPostgres:
		return "bytea"
	case conformance.BackendMSSQL:
		if n == 0 || n > 8000 {
			n = -1
		}
	default:
		if n == 0 {
			return "longblob"
		}
		if n > 65535 {
			return "mediumblob"
		}
	}
	return "varbinary(" + strconv.Itoa(n) + ")"
}

func checkTypes(t *testing.T, b liveDB, table string, sizes map[string]int) {
	t.Helper()
	got := bzTypes(t, b, table)
	for col, n := range sizes {
		if want := bzWant(b, n); got[col] != want {
			t.Errorf("%s.%s is %q, want %q", table, col, got[col], want)
		}
	}
}

func noChange[T any](t *testing.T, sess liteorm.Session) {
	t.Helper()
	ch, err := orm.Diff[T](context.Background(), sess)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Empty() {
		t.Errorf("Diff[%T] = %+v, want no change", *new(T), ch)
	}
}

// TestBinarySize: size gives a binary column its length where the dialect has such a
// type, so it can be a key, a foreign key and an index column, and the join table has
// columns of the same types.
func TestBinarySize(t *testing.T) {
	ctx := context.Background()
	tables := []string{"bz_user_groups", "bz_posts", "bz_groups", "bz_users"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			models := []any{bzUser{}, bzGroup{}, bzPost{}}
			for range 2 { // the second changes nothing
				if err := orm.AutoMigrateAll(ctx, b.db, models); err != nil {
					t.Fatal(err)
				}
			}
			checkTypes(t, b, "bz_users", map[string]int{
				"user_key": 16, "digest": 32, "alias": 20, "maybe": 21, "pointer": 22, "encoded": 300,
				"picture": 70000, "plain": 0, "max_col": 0,
			})
			checkTypes(t, b, "bz_posts", map[string]int{"user_key": 16})
			checkTypes(t, b, "bz_groups", map[string]int{"code": 12})
			checkTypes(t, b, "bz_user_groups", map[string]int{"user_key": 16, "group_code": 12})
			noChange[bzUser](t, b.db)
			noChange[bzPost](t, b.db)
			noChange[bzGroup](t, b.db)

			users := orm.NewRepo[bzUser](b.db)
			key, pointer := bytes.Repeat([]byte{0, 0xff}, 8), []byte{0, 1, 0}
			u := &bzUser{
				Key: key, Digest: bytes.Repeat([]byte{7}, 32), Alias: bzDigest{}, Maybe: sql.Null[[]byte]{V: pointer, Valid: true},
				Pointer: &pointer, Encoded: map[string]int{"a": 1}, Picture: bytes.Repeat([]byte{9}, 70000),
				Groups: []bzGroup{{Code: []byte("staff")}},
			}
			if err := orm.NewRepo[bzGroup](b.db).Create(ctx, &u.Groups[0]); err != nil {
				t.Fatal(err)
			}
			if err := users.CreateWithRelations(ctx, u); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := orm.NewRepo[bzPost](b.db).Create(ctx, &bzPost{UserKey: key}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := users.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Key, key) || !bytes.Equal(got.Digest, u.Digest) || got.Alias == nil || len(got.Alias) != 0 ||
				!bytes.Equal(got.Maybe.V, pointer) || got.Pointer == nil || !bytes.Equal(*got.Pointer, pointer) ||
				got.Encoded["a"] != 1 || !bytes.Equal(got.Picture, u.Picture) || got.Plain != nil || got.Max != nil {
				t.Errorf("read %+v", got)
			}
			rows := []bzUser{got}
			if err := orm.NewPreloader[bzUser](b.db).With("Posts").With("Groups").Load(ctx, rows); err != nil {
				t.Fatal(err)
			}
			if len(rows[0].Posts) != 2 || len(rows[0].Groups) != 1 || string(rows[0].Groups[0].Code) != "staff" {
				t.Errorf("loaded %d posts and the groups %v, want 2 and staff", len(rows[0].Posts), rows[0].Groups)
			}
			if n, err := users.Filter(query.Col[[]byte]("digest").Eq(u.Digest)).Count(ctx); err != nil || n != 1 {
				t.Errorf("%d users have the digest, %v; want 1", n, err)
			}

			if created, err := users.CreateIfAbsent(ctx, bzUserOf(key, []byte("other")), "user_key"); err != nil || created {
				t.Errorf("a second row with the key: created %t, %v", created, err)
			}
			if err := users.Create(ctx, bzUserOf([]byte("k2"), u.Digest)); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("a second row with the digest: %v, want ErrUnique", err)
			}
			if err := orm.NewRepo[bzPost](b.db).Create(ctx, &bzPost{UserKey: []byte("nobody")}); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("a post of no user: %v, want ErrForeignKey", err)
			}
			if err := users.Upsert(ctx, bzUserOf(key, []byte("new")), query.OnConflict("user_key").DoUpdate("digest")); err != nil {
				t.Fatal(err)
			}
			if got, err = users.Get(ctx, key); err != nil || string(got.Digest) != "new" {
				t.Errorf("after the upsert the digest is %q, %v", got.Digest, err)
			}

			err = users.Create(ctx, bzUserOf(bytes.Repeat([]byte{1}, 17), []byte("long")))
			if limited := strings.HasPrefix(bzWant(b, 16), "varbinary"); limited != (err != nil) {
				t.Errorf("a key of 17 bytes: err = %v", err)
			}
		})
	}
}

type bzText struct {
	ID   int64
	Rank string `orm:"rank_col,type:bytes,size:24,uniqueindex:ux_bz_rank"`
	Gorm string `gorm:"column:gorm_col;type:bytes;size:25"`
}

func (bzText) TableName() string { return "bz_texts" }

// TestBinarySizeOfText: type:bytes takes the size as a []byte field does.
func TestBinarySizeOfText(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bz_texts")
			t.Cleanup(func() { dropTables(t, b.db, "bz_texts") })
			if err := orm.AutoMigrate[bzText](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			checkTypes(t, b, "bz_texts", map[string]int{"rank_col": 24, "gorm_col": 25})
			noChange[bzText](t, b.db)
			if b.id == conformance.BackendMSSQL {
				return // it doesn't convert a string to a binary value
			}
			repo := orm.NewRepo[bzText](b.db)
			for _, rank := range []string{"a0", "Zz"} {
				if err := repo.Create(ctx, &bzText{Rank: rank}); err != nil {
					t.Fatal(err)
				}
			}
			first, err := repo.OrderBy(query.Asc(query.Col[string]("rank_col"))).First(ctx)
			if err != nil || first.Rank != "Zz" {
				t.Errorf("the first rank is %q, %v; want Zz", first.Rank, err)
			}
		})
	}
}

type bzDefault struct {
	ID    int64
	State []byte `orm:"state,size:4,notnull,omitzero,default:0x6100"`
}

func (bzDefault) TableName() string { return "bz_defaults" }

// TestBinarySizeWithDefault: a binary column with a length can have a default, which MySQL
// doesn't allow for a BLOB.
func TestBinarySizeWithDefault(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if !strings.HasPrefix(bzWant(b, 4), "varbinary") {
			continue // another literal
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bz_defaults")
			t.Cleanup(func() { dropTables(t, b.db, "bz_defaults") })
			if err := orm.AutoMigrate[bzDefault](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			noChange[bzDefault](t, b.db)
			v := &bzDefault{}
			if err := orm.NewRepo[bzDefault](b.db).Create(ctx, v); err != nil {
				t.Fatal(err)
			}
			if want := []byte{'a', 0}; !bytes.Equal(v.State, want) {
				t.Errorf("the field holds %v, want %v", v.State, want)
			}
		})
	}
}

type bzOld struct {
	ID   int64
	Hash []byte `orm:"hash,size:32"`
	Free []byte `orm:"free"`
}

func (bzOld) TableName() string { return "bz_olds" }

// TestBinarySizeOfOtherTable: a table whose binary columns have another length, or none,
// is left as it is, and Diff reports nothing, as for a text column of another length.
func TestBinarySizeOfOtherTable(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if !strings.HasPrefix(bzWant(b, 4), "varbinary") {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bz_olds")
			t.Cleanup(func() { dropTables(t, b.db, "bz_olds") })
			if err := orm.AutoMigrate[bzOld](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for _, sizes := range []map[string]int{{"hash": 0, "free": 20}, {"hash": 8, "free": 0}} {
				execAll(t, b.db, "ALTER TABLE bz_olds DROP COLUMN hash", "ALTER TABLE bz_olds DROP COLUMN free")
				for col, n := range sizes {
					typ := strings.ReplaceAll(bzWant(b, n), "(-1)", "(max)")
					execAll(t, b.db, "ALTER TABLE bz_olds ADD "+col+" "+typ+" NULL")
				}
				if err := orm.AutoMigrate[bzOld](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				checkTypes(t, b, "bz_olds", sizes)
				noChange[bzOld](t, b.db)
			}
			execAll(t, b.db, "ALTER TABLE bz_olds DROP COLUMN hash", "ALTER TABLE bz_olds ADD hash BIGINT NULL")
			ch, err := orm.Diff[bzOld](ctx, b.db)
			if err != nil || len(ch.Changed) != 1 || ch.Changed[0].Column != "hash" || ch.Changed[0].To != "VARBINARY(32)" {
				t.Errorf("Diff of a BIGINT column = %+v, %v; want a change to VARBINARY(32)", ch.Changed, err)
			}
		})
	}
}

// TestBinarySizeCutOff: a MySQL session without strict mode stores the first n bytes of a
// longer value, as it does with text.
func TestBinarySizeCutOff(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendMySQL && b.id != conformance.BackendMariaDB {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bz_olds")
			t.Cleanup(func() { dropTables(t, b.db, "bz_olds") })
			if err := orm.AutoMigrate[bzOld](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			long := &bzOld{Hash: bytes.Repeat([]byte{5}, 33)}
			if err := orm.NewRepo[bzOld](b.db).Create(ctx, long); err == nil {
				t.Error("a value of 33 bytes was stored in 32")
			}
			err := b.db.RunPinned(ctx, func(db *liteorm.DB) error {
				execAll(t, db, "SET SESSION sql_mode = ''")
				defer execAll(t, db, "SET SESSION sql_mode = DEFAULT")
				repo := orm.NewRepo[bzOld](db)
				if err := repo.Create(ctx, long); err != nil {
					return err
				}
				got, err := repo.Get(ctx, long.ID)
				if len(got.Hash) != 32 {
					t.Errorf("stored %d bytes, want 32", len(got.Hash))
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
