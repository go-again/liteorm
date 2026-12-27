package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type btyRow struct {
	ID int64   `orm:"id,pk,noauto"`
	V  *string `orm:"v"`
}

func (btyRow) TableName() string { return "bty_rows" }

// btyKeyed has a default, which makes the bulk insert go by the rows that leave it out.
type btyKeyed struct {
	ID int64   `orm:"id,pk,noauto"`
	V  *string `orm:"v"`
	N  int64   `orm:"n,default:7,omitzero"`
}

func (btyKeyed) TableName() string { return "bty_rows" }

// TestBulkInsertTypes stores the same values with InsertMany as with Insert in columns of
// types that a COPY has no text form for, in each query mode of pgx.
func TestBulkInsertTypes(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres scenario")
	}
	setup, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setup.Close() })
	exec := func(db *liteorm.DB, text string) {
		t.Helper()
		if _, err := db.Exec(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	drop := func() {
		_, err := setup.Exec(context.Background(), "DROP TABLE IF EXISTS bty_rows; DROP TYPE IF EXISTS bty_pair; DROP TYPE IF EXISTS bty_mood")
		if err != nil {
			t.Error(err)
		}
	}
	drop()
	t.Cleanup(drop)
	exec(setup, "CREATE TYPE bty_pair AS (a int, b text)")
	exec(setup, "CREATE TYPE bty_mood AS ENUM ('sad', 'ok', 'happy')")
	for _, mode := range []string{"cache_statement", "simple_protocol"} {
		for _, c := range []struct{ typ, value string }{
			{"MONEY", "-$999.99"}, {"PG_LSN", "0/16B374"}, {"REGCLASS", "pg_type"}, {"REGTYPE", "text"},
			{"TIMETZ", "10:11:12+02"}, {"TSQUERY", "'a' & 'b'"}, {"JSONPATH", `$."a"`},
			{"BTY_PAIR", "(1,x)"}, {"BTY_MOOD", "happy"}, {"BTY_MOOD[]", "{ok,sad}"},
			{"VARCHAR(20)", "text"}, {"UUID", "b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"},
		} {
			t.Run(mode+"/"+c.typ, func(t *testing.T) {
				// A connection remembers the types of the columns of a table.
				db, err := postgres.Open(ctx, withDSNOption(dsn, "default_query_exec_mode="+mode))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				exec(db, "DROP TABLE IF EXISTS bty_rows")
				exec(db, fmt.Sprintf("CREATE TABLE bty_rows (id BIGINT PRIMARY KEY, v %s, n BIGINT DEFAULT 7)", c.typ))
				v := c.value
				if err := query.NewRepo[btyRow](db).InsertMany(ctx, []btyRow{{ID: 1, V: &v}, {ID: 2}}); err != nil {
					t.Error("InsertMany:", err)
				}
				if err := query.NewRepo[btyKeyed](db).InsertMany(ctx, []btyKeyed{{ID: 3, V: &v}}); err != nil {
					t.Error("InsertMany with a default:", err)
				}
				if err := orm.NewRepo[btyRow](db).CreateMany(ctx, []*btyRow{{ID: 4, V: &v}}, 0); err != nil {
					t.Error("CreateMany:", err)
				}
				err = db.RunPinned(ctx, func(s *liteorm.DB) error {
					return query.NewRepo[btyRow](s).InsertMany(ctx, []btyRow{{ID: 5, V: &v}})
				})
				if err != nil {
					t.Error("InsertMany on a pinned connection:", err)
				}
				rows, err := query.Raw[btyRow](ctx, db, "SELECT id, v::text AS v FROM bty_rows ORDER BY id")
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 5 {
					t.Errorf("%d rows, want 5", len(rows))
				}
				for _, r := range rows {
					if r.ID == 2 && r.V != nil || r.ID != 2 && (r.V == nil || *r.V != c.value) {
						t.Errorf("row %d holds %s, want %s", r.ID, btyText(r.V), c.value)
					}
				}
			})
		}
	}
}

func btyText(s *string) string {
	if s == nil {
		return "NULL"
	}
	return *s
}

// TestBulkInsertWriteOnly: a role that may write to a table and not read it, as one for an
// audit log, inserts many rows.
func TestBulkInsertWriteOnly(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres scenario")
	}
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	drop := func() {
		_, err := db.Exec(context.Background(), "DROP TABLE IF EXISTS bty_rows; DROP ROLE IF EXISTS bty_writer")
		if err != nil {
			t.Error(err)
		}
	}
	drop()
	defer drop()
	for _, text := range []string{
		"CREATE TABLE bty_rows (id BIGINT PRIMARY KEY, v TEXT)",
		"CREATE ROLE bty_writer",
		"GRANT INSERT ON bty_rows TO bty_writer",
	} {
		if _, err := db.Exec(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	v := "text"
	err = db.RunPinned(ctx, func(s *liteorm.DB) error {
		if _, err := s.Exec(ctx, "SET ROLE bty_writer"); err != nil {
			return err
		}
		insertErr := query.NewRepo[btyRow](s).InsertMany(ctx, []btyRow{{ID: 1, V: &v}, {ID: 2}})
		_, err := s.Exec(ctx, "RESET ROLE")
		return errors.Join(insertErr, err)
	})
	if err != nil {
		t.Error("InsertMany:", err)
	}
	if n, err := query.Select[btyRow](db).Count(ctx); err != nil || n != 2 {
		t.Errorf("%d rows, %v; want 2", n, err)
	}
}
