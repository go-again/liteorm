package sqlite_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type remoteBytes []byte

// nilValuer yields a nil byte slice, as a type that encodes its zero value to nothing does.
type nilValuer struct{ B []byte }

func (v nilValuer) Value() (driver.Value, error) { return v.B, nil }
func (v *nilValuer) Scan(src any) error {
	v.B, _ = src.([]byte)
	return nil
}

type remoteDoc struct {
	ID    int64
	Plain []byte
	Named remoteBytes
	Raw   json.RawMessage
	Val   nilValuer
	Ptr   *[]byte
}

func (remoteDoc) TableName() string { return "remote_docs" }

// remoteDocTypes returns the storage class of every byte column, a line for each row.
func remoteDocTypes(t *testing.T, sess liteorm.Session) []string {
	t.Helper()
	rows, err := sess.QueryContext(context.Background(), "SELECT typeof(plain)||' '||typeof(named)||' '||typeof(raw)||' '||typeof(val)||' '||typeof(ptr) FROM remote_docs ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRemote_NilBytesAreNull: a nil byte slice, in whatever type it comes, is NULL in a remote
// session as in a local one, in every way to write a row and in a condition, and an empty
// slice that is not nil stays an empty blob.
func TestRemote_NilBytesAreNull(t *testing.T) {
	const null, empty = "null null null null null", "blob blob blob blob blob"
	ctx := context.Background()
	db := openRemoteFake(t)
	if err := orm.AutoMigrate[remoteDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	var none []byte
	zero := remoteDoc{Ptr: &none}
	full := func() remoteDoc {
		return remoteDoc{Plain: []byte{}, Named: remoteBytes{}, Raw: json.RawMessage{}, Val: nilValuer{B: []byte{}}, Ptr: &[]byte{}}
	}
	insert := func(sess liteorm.Session, d remoteDoc) error {
		_, err := sess.ExecContext(ctx, "INSERT INTO remote_docs (plain, named, raw, val, ptr) VALUES (?, ?, ?, ?, ?)", d.Plain, d.Named, d.Raw, d.Val, d.Ptr)
		return err
	}
	for _, c := range []struct {
		name string
		do   func(sess liteorm.Session, d remoteDoc) error
	}{
		{"orm create", func(sess liteorm.Session, d remoteDoc) error { return orm.NewRepo[remoteDoc](sess).Create(ctx, &d) }},
		{"orm batch", func(sess liteorm.Session, d remoteDoc) error {
			return orm.NewRepo[remoteDoc](sess).CreateInBatches(ctx, []*remoteDoc{&d}, 10)
		}},
		{"query insert", func(sess liteorm.Session, d remoteDoc) error { return query.NewRepo[remoteDoc](sess).Insert(ctx, &d) }},
		{"query batch", func(sess liteorm.Session, d remoteDoc) error {
			return query.NewRepo[remoteDoc](sess).InsertMany(ctx, []remoteDoc{d})
		}},
		{"exec", insert},
		{"update", func(sess liteorm.Session, d remoteDoc) error {
			other := full()
			if d.Plain != nil {
				other = zero
			}
			if err := query.NewRepo[remoteDoc](sess).Insert(ctx, &other); err != nil {
				return err
			}
			d.ID = other.ID
			return query.NewRepo[remoteDoc](sess).Update(ctx, &d)
		}},
		{"transaction", func(sess liteorm.Session, d remoteDoc) error {
			return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return insert(tx, d) })
		}},
		{"pinned", func(_ liteorm.Session, d remoteDoc) error {
			return db.RunPinned(ctx, func(p *liteorm.DB) error { return insert(p, d) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, "DELETE FROM remote_docs"); err != nil {
				t.Fatal(err)
			}
			for _, d := range []remoteDoc{zero, full()} {
				if err := c.do(db, d); err != nil {
					t.Fatal(err)
				}
			}
			if got := remoteDocTypes(t, db); !slices.Equal(got, []string{null, empty}) {
				t.Errorf("stored %q, want %q and %q", got, null, empty)
			}
		})
	}

	for _, arg := range []any{none, remoteBytes(nil), json.RawMessage(nil), nilValuer{}, &none, sql.Named("p", none)} {
		rows, err := query.Raw[struct{ T string }](ctx, db, "SELECT typeof(?) AS t", arg)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(rows); got != "[{null}]" {
			t.Errorf("%T as a query argument is %s, want null", arg, got)
		}
	}
}
