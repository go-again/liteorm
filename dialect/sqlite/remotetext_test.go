package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type (
	remoteName string
	remoteText struct {
		ID   int64      `orm:"id,pk"`
		Name remoteName `orm:"name"`
		Raw  []byte     `orm:"raw"`
	}
)

func (remoteText) TableName() string { return "remote_text" }

// TestRemote_InvalidTextRefused: a string that the way to the server would change is refused
// in every form an argument has, in and outside a transaction. The same bytes as a []byte
// arrive, and so does text of any other kind.
func TestRemote_InvalidTextRefused(t *testing.T) {
	const invalid = "caf\xe9"
	ctx := context.Background()
	db := openRemoteFake(t)
	if err := orm.AutoMigrate[remoteText](ctx, db); err != nil {
		t.Fatal(err)
	}
	s, named := invalid, remoteName(invalid)
	p := &s
	both := func(t *testing.T, check func(t *testing.T, sess liteorm.Transactor)) {
		check(t, db)
		if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			check(t, tx)
			return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error { check(t, tx); return nil })
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.RunPinned(ctx, func(p *liteorm.DB) error { check(t, p); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	both(t, func(t *testing.T, sess liteorm.Transactor) {
		refused := func(what string, err error) {
			t.Helper()
			if !errors.Is(err, liteorm.ErrInvalidArgument) || !strings.Contains(err.Error(), "[]byte") || strings.Contains(err.Error(), "caf") {
				t.Errorf("%s: %v, want ErrInvalidArgument that names the way out and not the value", what, err)
			}
		}
		for name, a := range map[string]any{
			"string": invalid, "pointer": p, "pointer, twice": &p, "named type": named, "pointer to one": &named,
			"NullString": sql.NullString{String: invalid, Valid: true}, "Null": sql.Null[string]{V: invalid, Valid: true}, "surrogate": "\xed\xa0\x80", "cut short": "\xe2\x82",
		} {
			_, err := sess.ExecContext(ctx, "INSERT INTO remote_text (name) VALUES (?)", a)
			refused(name, err)
			rows, err := sess.QueryContext(ctx, "SELECT ?", a)
			refused(name+", read", err)
			if err == nil {
				_ = rows.Close()
			}
		}
		_, err := sess.ExecContext(ctx, "INSERT INTO remote_text (name) VALUES (:n)", sql.Named("n", invalid))
		refused("sql.NamedArg", err)
		refused("a model", orm.NewRepo[remoteText](sess).Create(ctx, &remoteText{Name: invalid}))
		_, err = query.Select[remoteText](sess).Filter(query.Col[remoteName]("name").In("a", invalid)).All(ctx)
		refused("a filter", err)

		for _, ok := range []remoteName{"", "café", "日本語 👩‍👩‍👧", "\ufffd", "a\x00b"} {
			row := &remoteText{Name: ok, Raw: []byte(invalid)}
			if err := orm.NewRepo[remoteText](sess).Create(ctx, row); err != nil {
				t.Errorf("%q: %v", ok, err)
				continue
			}
			got, err := query.Select[remoteText](sess).Filter(query.Col[int64]("id").Eq(row.ID)).First(ctx)
			if err != nil || got.Name != ok || string(got.Raw) != invalid {
				t.Errorf("%q, %q read back as %+v, %v", ok, invalid, got, err)
			}
		}
	})

	pool, err := sql.Open(gosqlite.DriverName, filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	local := sqlite.WrapDB(pool)
	defer func() { _ = local.Close() }()
	read := func(sess liteorm.Session) {
		if got, err := query.Raw[string](ctx, sess, "SELECT ?", invalid); err != nil || got[0] != invalid {
			t.Errorf("on a local pool: %q, %v", got, err)
		}
	}
	read(local)
	if err := liteorm.Transaction(ctx, local, func(tx *liteorm.BoundTx) error { read(tx); return nil }); err != nil {
		t.Fatal(err)
	}
}
