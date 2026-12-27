package postgres_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/query"
)

type utName string

type utBytes struct{ s string }

func (b utBytes) Value() (driver.Value, error) { return []byte(b.s), nil }

type utRow struct {
	ID   int64  `orm:"id,pk,noauto"`
	Word []byte `orm:"word"`
	Doc  []byte `orm:"doc"`
	Name string `orm:"name"`
}

func (utRow) TableName() string { return "ut_rows" }

// utCreate makes the types and the table.
func utCreate(t *testing.T, sess liteorm.Session) {
	t.Helper()
	for _, q := range []string{
		"CREATE EXTENSION IF NOT EXISTS citext",
		"CREATE DOMAIN ut_doc AS text CHECK (VALUE <> '')",
		"CREATE DOMAIN ut_short AS ut_doc",
		"CREATE DOMAIN ut_blob AS bytea",
		"CREATE TABLE ut_rows (id BIGINT PRIMARY KEY, word citext, doc ut_doc, name ut_short, blob ut_blob)",
	} {
		if _, err := sess.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func utDrop(t *testing.T, db *liteorm.DB) {
	t.Helper()
	for _, q := range []string{"DROP TABLE IF EXISTS ut_rows", "DROP DOMAIN IF EXISTS ut_short", "DROP DOMAIN IF EXISTS ut_doc", "DROP DOMAIN IF EXISTS ut_blob"} {
		if _, err := db.ExecContext(context.WithoutCancel(t.Context()), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// Bytes for a CITEXT column or a domain over a text type are its text, whatever they come
// from, and the values of other types are what they always were.
func TestBytesOfUserTypes(t *testing.T) {
	setup := openPG(t)
	utDrop(t, setup)
	utCreate(t, setup)
	t.Cleanup(func() { utDrop(t, setup) })
	for _, mode := range []string{"cache_statement", "cache_describe", "exec", "simple_protocol"} {
		t.Run(mode, func(t *testing.T) {
			db, ctx := openWith(t, mode), t.Context()
			for _, col := range []string{"word", "doc", "name"} {
				for _, c := range []struct {
					arg   any
					want  string
					found bool // the argument compares with a text column too
				}{
					{[]byte("ab"), "ab", true}, {[]byte(`\x6162`), `\x6162`, true}, {json.RawMessage(`{"a":1}`), `{"a":1}`, true}, {utBytes{"é"}, "é", true},
					{new([]byte("p")), "p", true}, {"text", "text", true}, {utName("named"), "named", true}, {int64(5), "5", false}, {true, "t", false}, {2.5, "2.5", false},
				} {
					if _, err := db.ExecContext(ctx, "DELETE FROM ut_rows"); err != nil {
						t.Fatal(err)
					}
					if _, err := db.ExecContext(ctx, "INSERT INTO ut_rows (id, "+col+") VALUES (1, $1)", c.arg); err != nil {
						t.Errorf("%s of %T: %v", col, c.arg, err)
						continue
					}
					var got string
					var raw []byte
					var back any
					if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT %[1]s, %[1]s, %[1]s FROM ut_rows", col)).Scan(&got, &raw, &back); err != nil || got != c.want || string(raw) != c.want || back != c.want {
						t.Errorf("%s of %T %v = %q, %q, %v, %v; want %q", col, c.arg, c.arg, got, raw, back, err, c.want)
					}
					if n := 0; c.found {
						if err := db.QueryRowContext(ctx, "SELECT count(*) FROM ut_rows WHERE "+col+" = $1", c.arg).Scan(&n); err != nil || n != 1 {
							t.Errorf("%s = %T finds %d rows, %v; want 1", col, c.arg, n, err)
						}
					}
				}
			}
			// NULL, a number read from the text, and a domain that does hold bytes.
			var null *string
			var n int
			var blob []byte
			if _, err := db.ExecContext(ctx, "UPDATE ut_rows SET doc = $1, word = $2, blob = $3", []byte(nil), "42", []byte{0, 255}); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, "SELECT doc, word, blob FROM ut_rows").Scan(&null, &n, &blob); err != nil || null != nil || n != 42 || !slices.Equal(blob, []byte{0, 255}) {
				t.Errorf("read %v, %v, %v, %v; want NULL, 42 and the bytes 0 and 255", null, n, blob, err)
			}
		})
	}
}

// A type that a program creates counts from then on, on the connection that created it and
// on those that were open before.
func TestUserTypeCreatedLater(t *testing.T) {
	for _, in := range []string{"pool", "transaction", "pinned"} {
		t.Run(in, func(t *testing.T) {
			db, ctx := openPG(t), t.Context()
			utDrop(t, db)
			t.Cleanup(func() { utDrop(t, db) })
			// Two connections that know nothing of the types.
			a, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			b, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = a.Rollback(ctx), b.Rollback(ctx)
			row := func(id int64) *utRow { return &utRow{ID: id, Word: []byte("w"), Doc: []byte("d"), Name: "n"} }
			work := func(sess liteorm.Session) error {
				utCreate(t, sess)
				return query.NewRepo[utRow](sess).Insert(ctx, row(1))
			}
			switch in {
			case "pool":
				err = work(db)
			case "transaction":
				err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return work(tx) })
			case "pinned":
				err = db.RunPinned(ctx, func(db *liteorm.DB) error { return work(db) })
			}
			if err != nil {
				t.Fatal(err)
			}
			// Each connection of the pool, held at the same time.
			for id := int64(2); id < 5; id++ {
				tx, err := db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := query.NewRepo[utRow](tx).Insert(ctx, row(id)); err != nil {
					t.Fatal(err)
				}
				var bad int
				if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM ut_rows WHERE word <> 'w' OR doc <> 'd'").Scan(&bad); err != nil || bad != 0 {
					t.Errorf("connection %d: %d wrong rows, %v", id, bad, err)
				}
			}
		})
	}
}

// The hooks of a configuration run as before, and a type that one of them registers stays.
func TestUserTypesKeepHooks(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the live Postgres tests")
	}
	setup, ctx := openPG(t), t.Context()
	utDrop(t, setup)
	utCreate(t, setup)
	t.Cleanup(func() { utDrop(t, setup) })
	for _, hook := range []string{"PrepareConn", "BeforeAcquire"} {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		acquired := 0
		if hook == "PrepareConn" {
			cfg.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) { acquired++; return true, nil }
		} else {
			cfg.BeforeAcquire = func(context.Context, *pgx.Conn) bool { acquired++; return true } //nolint:staticcheck // deprecated, but still honoured
		}
		var own uint32
		cfg.AfterConnect = func(ctx context.Context, pc *pgx.Conn) error {
			typ, err := pc.LoadType(ctx, "ut_doc")
			if err == nil {
				own = typ.OID
				pc.TypeMap().RegisterType(typ)
			}
			return err
		}
		db, err := postgres.OpenConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "CREATE EXTENSION IF NOT EXISTS citext"); err != nil {
			t.Fatal(err)
		}
		pool, _ := postgres.Pool(db)
		pc, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ, ok := pc.Conn().TypeMap().TypeForOID(own); !ok || typ.Name != "ut_doc" {
			t.Errorf("%s: the program's own type became %+v", hook, typ)
		}
		pc.Release()
		if acquired < 3 {
			t.Errorf("%s ran %d times", hook, acquired)
		}
		_ = db.Close()
	}
}
