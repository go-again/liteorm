package conformance_test

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mysql"
	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// backslashSession is a MySQL-family session, opened with the server's own
// sql_mode or with NO_BACKSLASH_ESCAPES added to it.
type backslashSession struct {
	name string
	db   *liteorm.DB
	// plain: the session's sql_mode has NO_BACKSLASH_ESCAPES.
	plain bool
}

// backslashSessions opens each MySQL and MariaDB server whose DSN is set twice:
// as the DSN says, and with the DSN parameter sql_mode adding
// NO_BACKSLASH_ESCAPES, which the driver sets on every connection of the pool.
// It skips the test when no such DSN is set.
func backslashSessions(t *testing.T) []backslashSession {
	t.Helper()
	out := openBackslashSessions(t)
	if len(out) == 0 {
		t.Skip("set LITEORM_MYSQL_DSN or LITEORM_MARIADB_DSN to run the backslash escape scenarios")
	}
	return out
}

// openBackslashSessions is backslashSessions with opts, and none when no DSN is
// set.
func openBackslashSessions(t *testing.T, opts ...liteorm.Option) []backslashSession {
	t.Helper()
	ctx := context.Background()
	noEscapes := "sql_mode=" + url.QueryEscape("CONCAT(@@sql_mode, ',NO_BACKSLASH_ESCAPES')")
	var out []backslashSession
	for _, s := range []struct {
		id  conformance.BackendID
		env string
	}{{conformance.BackendMySQL, "LITEORM_MYSQL_DSN"}, {conformance.BackendMariaDB, "LITEORM_MARIADB_DSN"}} {
		dsn := os.Getenv(s.env)
		if dsn == "" {
			continue
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		for _, plain := range []bool{false, true} {
			name, open := string(s.id), dsn
			if plain {
				name, open = name+"/no_backslash_escapes", dsn+sep+noEscapes
			}
			db, err := mysql.Open(ctx, open, opts...)
			if err != nil {
				t.Fatalf("open %s: %v", name, err)
			}
			t.Cleanup(func() { _ = db.Close() })
			out = append(out, backslashSession{name: name, db: db, plain: plain})
		}
	}
	return out
}

// sessionEscapes reports whether a backslash escapes in the session's string
// literals, from its sql_mode, and checks that the dialect says the same.
func sessionEscapes(t *testing.T, s backslashSession) bool {
	t.Helper()
	modes, err := query.Raw[string](context.Background(), s.db, "SELECT @@SESSION.sql_mode")
	if err != nil || len(modes) != 1 {
		t.Fatalf("sql_mode: %v, %v", modes, err)
	}
	escapes := !slices.Contains(strings.Split(modes[0], ","), "NO_BACKSLASH_ESCAPES")
	if s.plain && escapes {
		t.Fatalf("sql_mode %q lacks NO_BACKSLASH_ESCAPES", modes[0])
	}
	if got := s.db.Dialect().Features().Has(dialect.FeatBackslashEscapes); got != escapes {
		t.Fatalf("FeatBackslashEscapes = %v under sql_mode %q", got, modes[0])
	}
	return escapes
}

// TestBackslashEscapedMarkers: a ? marker statement is read as the session's
// server reads it. With backslash escapes 'it\'s ?' is one literal, so the
// statement has one marker; under NO_BACKSLASH_ESCAPES 'C:\' ends at its second
// quote, and the marker after it is one.
func TestBackslashEscapedMarkers(t *testing.T) {
	ctx := context.Background()
	for _, s := range backslashSessions(t) {
		t.Run(s.name, func(t *testing.T) {
			const escaped = `SELECT CONCAT('it\'s ?', ?)`
			const plain = `SELECT CONCAT('C:\', ?, 'x')`
			if sessionEscapes(t, s) {
				got, err := query.RawWithMarkers[string](ctx, s.db, escaped, "!")
				if err != nil || !slices.Equal(got, []string{"it's ?!"}) {
					t.Errorf("%s = %q, %v; want it's ?!", escaped, got, err)
				}
				return
			}
			got, err := query.RawWithMarkers[string](ctx, s.db, plain, "y")
			if err != nil || !slices.Equal(got, []string{`C:\yx`}) {
				t.Errorf("%s = %q, %v; want C:\\yx", plain, got, err)
			}
			// Here 'it\' ends the literal, so the statement has two markers.
			if _, err := query.RawWithMarkers[string](ctx, s.db, escaped, "!"); err == nil || !strings.Contains(err.Error(), "2 ? markers for 1 arguments") {
				t.Errorf("%s under NO_BACKSLASH_ESCAPES: %v; want the marker count error", escaped, err)
			}
		})
	}
}

// TestBackslashEscapedMigration: a migration file is split into statements as
// the session's server reads its string literals, so a ';' in a literal with an
// escaped quote does not end the statement, and under NO_BACKSLASH_ESCAPES one
// after a literal that ends in a backslash does.
func TestBackslashEscapedMigration(t *testing.T) {
	ctx := context.Background()
	for _, s := range backslashSessions(t) {
		t.Run(s.name, func(t *testing.T) {
			execAll(t, s.db, "DROP TABLE IF EXISTS escaped_rows", "DROP TABLE IF EXISTS escaped_ledger")
			t.Cleanup(func() { execAll(t, s.db, "DROP TABLE IF EXISTS escaped_rows", "DROP TABLE IF EXISTS escaped_ledger") })

			body := "INSERT INTO escaped_rows (id, note) VALUES (1, 'it\\'s; ok'), (2, \"a \\\"b\\\"; c\");\n"
			want := []string{"it's; ok", `a "b"; c`}
			if !sessionEscapes(t, s) {
				body = "INSERT INTO escaped_rows (id, note) VALUES (1, 'C:\\');\nINSERT INTO escaped_rows (id, note) VALUES (2, 'it''s; ok');\n"
				want = []string{`C:\`, "it's; ok"}
			}
			file := "-- +goose Up\nCREATE TABLE escaped_rows (id INT NOT NULL PRIMARY KEY, note VARCHAR(40) NOT NULL);\n" + body +
				"-- +goose Down\nDROP TABLE escaped_rows;\n"
			migs, err := migrate.Load(fstest.MapFS{"001_escaped.sql": {Data: []byte(file)}})
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(s.db, migrate.WithLedgerTable("escaped_ledger"))
			if n, err := m.Up(ctx, migs); err != nil || n != 1 {
				t.Fatalf("Up = %d, %v; want 1 step\n%s", n, err, file)
			}
			got, err := query.Raw[string](ctx, s.db, "SELECT note FROM escaped_rows ORDER BY id")
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("notes = %q, %v; want %q", got, err, want)
			}
		})
	}
}

// TestBackslashTableName: a table whose name holds a backslash, with string
// defaults that hold backslashes and quotes, is created, found again and read
// back the same whether or not the session's backslashes escape: the catalog
// lookups and the defaults are written as literals both modes read alike, so a
// second AutoMigrate and Diff find nothing to change.
func TestBackslashTableName(t *testing.T) {
	ctx := context.Background()
	for _, s := range backslashSessions(t) {
		for path, provision := range map[string]func(*testing.T, *liteorm.DB){
			"CreateTable": func(*testing.T, *liteorm.DB) {},
			"AddColumn": func(t *testing.T, db *liteorm.DB) {
				if err := orm.AutoMigrate[slpBare](ctx, db); err != nil {
					t.Fatalf("AutoMigrate of the table without the columns: %v", err)
				}
			},
		} {
			t.Run(s.name+"/"+path, func(t *testing.T) {
				sessionEscapes(t, s)
				dropTables(t, s.db, "`slp\\item`")
				t.Cleanup(func() { dropTables(t, s.db, "`slp\\item`") })
				provision(t, s.db)
				for _, run := range []string{"first", "second"} {
					if err := orm.AutoMigrate[slpItem](ctx, s.db); err != nil {
						t.Fatalf("%s AutoMigrate: %v", run, err)
					}
				}
				if ch, err := orm.Diff[slpItem](ctx, s.db); err != nil || !ch.Empty() {
					t.Errorf("Diff after AutoMigrate = %+v, %v; want no changes", ch, err)
				}
				if ixs, err := orm.IntrospectIndexes(ctx, s.db, `slp\item`); err != nil || len(ixs) == 0 {
					t.Errorf("IntrospectIndexes = %+v, %v; want the model's index", ixs, err)
				}
				execAll(t, s.db, "INSERT INTO `slp\\item` (note, kind) VALUES ('n', 'k')")
				row, err := query.Select[slpItem](s.db).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				want := slpItem{ID: row.ID, Note: "n", Path: `C:\new\'dir'`, Trailing: `a\`, Quote: "it's", Kind: "k"}
				if row != want {
					t.Errorf("row = %+v\nwant  %+v", row, want)
				}
			})
		}
	}
}
