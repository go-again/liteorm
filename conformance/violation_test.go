package conformance_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type vioOwner struct {
	ID int64 `orm:"id,pk,noauto"`
	A  int64 `orm:"a"`
	B  int64 `orm:"b"`
}

func (vioOwner) TableName() string { return "vio_owners" }

type vioItem struct {
	ID    int64  `orm:"id,pk,noauto"`
	Owner int64  `orm:"owner_id"`
	Name  string `orm:"name,size:200"`
	N     *int64 `orm:"n"`
}

func (vioItem) TableName() string { return "vio_items" }

// vioTables creates the tables of the models, with a name for every constraint.
func vioTables(t *testing.T, db *liteorm.DB, deferrable string) {
	t.Helper()
	dropTables(t, db, "vio_items", "vio_owners")
	t.Cleanup(func() { dropTables(t, db, "vio_items", "vio_owners") })
	for _, stmt := range []string{
		"CREATE TABLE vio_owners (id INT NOT NULL, a INT NOT NULL, b INT NOT NULL, CONSTRAINT vio_owner_pk PRIMARY KEY (id), CONSTRAINT vio_ab UNIQUE (a, b))",
		"CREATE TABLE vio_items (id INT NOT NULL PRIMARY KEY, owner_id INT NOT NULL, name VARCHAR(200) NOT NULL, n INT NOT NULL, " +
			"CONSTRAINT vio_owner FOREIGN KEY (owner_id) REFERENCES vio_owners (id)" + deferrable + ", CONSTRAINT vio_positive CHECK (n > 0))",
		"CREATE UNIQUE INDEX vio_name ON vio_items (name)",
		"INSERT INTO vio_owners (id, a, b) VALUES (1, 1, 2)",
		"INSERT INTO vio_items (id, owner_id, name, n) VALUES (1, 1, 'n', 1)",
	} {
		if _, err := db.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// TestViolationOf: ViolationOf gives the names each database reports, and an empty field
// for the others.
func TestViolationOf(t *testing.T) {
	type names = liteorm.Violation
	one, null := new(int64(1)), (*int64)(nil)
	const lookalike = "x' for key 'y.z'. The duplicate key value is (1).\n"
	cases := []struct {
		what  string
		run   func(ctx context.Context, sess liteorm.Session) error
		kind  error
		wants map[conformance.BackendID]names
	}{
		{"primary key", func(ctx context.Context, sess liteorm.Session) error {
			return orm.NewRepo[vioOwner](sess).Create(ctx, &vioOwner{ID: 1, A: 5, B: 6})
		}, liteorm.ErrUnique, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Table: "vio_owners", Columns: []string{"id"}},
			conformance.BackendPostgres: {Table: "vio_owners", Constraint: "vio_owner_pk"},
			conformance.BackendMySQL:    {Table: "vio_owners", Constraint: "PRIMARY"},
			conformance.BackendMariaDB:  {Constraint: "PRIMARY"},
			conformance.BackendMSSQL:    {Table: "vio_owners", Constraint: "vio_owner_pk"},
		}},
		{"unique constraint", func(ctx context.Context, sess liteorm.Session) error {
			return query.NewRepo[vioOwner](sess).InsertMany(ctx, []vioOwner{{ID: 7, A: 7, B: 7}, {ID: 8, A: 1, B: 2}})
		}, liteorm.ErrUnique, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Table: "vio_owners", Columns: []string{"a", "b"}},
			conformance.BackendPostgres: {Table: "vio_owners", Constraint: "vio_ab"},
			conformance.BackendMySQL:    {Table: "vio_owners", Constraint: "vio_ab"},
			conformance.BackendMariaDB:  {Constraint: "vio_ab"},
			conformance.BackendMSSQL:    {Table: "vio_owners", Constraint: "vio_ab"},
		}},
		{"unique index", func(ctx context.Context, sess liteorm.Session) error {
			items := orm.NewRepo[vioItem](sess)
			if err := items.Create(ctx, &vioItem{ID: 2, Owner: 1, Name: lookalike, N: one}); err != nil {
				return errors.New("the first row: " + err.Error())
			}
			return items.Create(ctx, &vioItem{ID: 3, Owner: 1, Name: lookalike, N: one})
		}, liteorm.ErrUnique, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Table: "vio_items", Columns: []string{"name"}},
			conformance.BackendPostgres: {Table: "vio_items", Constraint: "vio_name"},
			conformance.BackendMySQL:    {Table: "vio_items", Constraint: "vio_name"},
			conformance.BackendMariaDB:  {Constraint: "vio_name"},
			conformance.BackendMSSQL:    {Table: "vio_items", Constraint: "vio_name"},
		}},
		{"not null", func(ctx context.Context, sess liteorm.Session) error {
			return orm.NewRepo[vioItem](sess).Create(ctx, &vioItem{ID: 4, Owner: 1, Name: "o", N: null})
		}, liteorm.ErrNotNull, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Table: "vio_items", Columns: []string{"n"}},
			conformance.BackendPostgres: {Table: "vio_items", Columns: []string{"n"}},
			conformance.BackendMySQL:    {Columns: []string{"n"}},
			conformance.BackendMariaDB:  {Columns: []string{"n"}},
			conformance.BackendMSSQL:    {Table: "vio_items", Columns: []string{"n"}},
		}},
		{"no value", func(ctx context.Context, sess liteorm.Session) error {
			_, err := sess.ExecContext(ctx, "INSERT INTO vio_items (id, owner_id, name) VALUES (4, 1, 'o')")
			return err
		}, liteorm.ErrNotNull, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Table: "vio_items", Columns: []string{"n"}},
			conformance.BackendPostgres: {Table: "vio_items", Columns: []string{"n"}},
			conformance.BackendMySQL:    {Columns: []string{"n"}},
			conformance.BackendMariaDB:  {Columns: []string{"n"}},
			conformance.BackendMSSQL:    {Table: "vio_items", Columns: []string{"n"}},
		}},
		{"check", func(ctx context.Context, sess liteorm.Session) error {
			_, err := query.Update[vioItem](sess).Set(query.Col[int64]("n").To(0)).Filter(query.Col[int64]("id").Eq(1)).Exec(ctx)
			return err
		}, liteorm.ErrCheck, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {Constraint: "vio_positive"},
			conformance.BackendPostgres: {Table: "vio_items", Constraint: "vio_positive"},
			conformance.BackendMySQL:    {Constraint: "vio_positive"},
			conformance.BackendMariaDB:  {Table: "vio_items", Constraint: "vio_positive"},
			conformance.BackendMSSQL:    {Table: "vio_items", Constraint: "vio_positive", Columns: []string{"n"}},
		}},
		{"no parent", func(ctx context.Context, sess liteorm.Session) error {
			return orm.NewRepo[vioItem](sess).Create(ctx, &vioItem{ID: 4, Owner: 9, Name: "o", N: one})
		}, liteorm.ErrForeignKey, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {},
			conformance.BackendPostgres: {Table: "vio_items", Constraint: "vio_owner"},
			conformance.BackendMySQL:    {Table: "vio_items", Constraint: "vio_owner", Columns: []string{"owner_id"}},
			conformance.BackendMariaDB:  {Table: "vio_items", Constraint: "vio_owner", Columns: []string{"owner_id"}},
			conformance.BackendMSSQL:    {Constraint: "vio_owner"},
		}},
		{"has children", func(ctx context.Context, sess liteorm.Session) error {
			return orm.NewRepo[vioOwner](sess).Delete(ctx, &vioOwner{ID: 1})
		}, liteorm.ErrForeignKey, map[conformance.BackendID]names{
			conformance.BackendSQLite:   {},
			conformance.BackendPostgres: {Table: "vio_items", Constraint: "vio_owner"},
			conformance.BackendMySQL:    {Table: "vio_items", Constraint: "vio_owner", Columns: []string{"owner_id"}},
			conformance.BackendMariaDB:  {Table: "vio_items", Constraint: "vio_owner", Columns: []string{"owner_id"}},
			conformance.BackendMSSQL:    {Table: "vio_items", Constraint: "vio_owner", Columns: []string{"owner_id"}},
		}},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			vioTables(t, b.db, "")
			for _, c := range cases {
				check := func(how string, err error) {
					t.Helper()
					got, ok := liteorm.ViolationOf(err)
					if !ok || !errors.Is(err, c.kind) || !reflect.DeepEqual(got, c.wants[b.id]) {
						t.Errorf("%s, %s: %+v, %v; want %+v (%v)", c.what, how, got, ok, c.wants[b.id], err)
					}
				}
				check("in a transaction", liteorm.Transaction(t.Context(), b.db, func(tx *liteorm.BoundTx) error { return c.run(t.Context(), tx) }))
				check("in a nested one", liteorm.Transaction(t.Context(), b.db, func(tx *liteorm.BoundTx) error {
					return liteorm.Transaction(t.Context(), tx, func(tx *liteorm.BoundTx) error { return c.run(t.Context(), tx) })
				}))
				check("on its own", c.run(t.Context(), b.db))
			}
		})
	}
}

// TestViolationOfRestrict: a parent held by a foreign key with ON DELETE or ON UPDATE
// RESTRICT breaks the foreign key, which Postgres reports with a code of its own since
// version 18.
func TestViolationOfRestrict(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendMSSQL {
			continue // no RESTRICT
		}
		t.Run(string(b.id), func(t *testing.T) {
			vioTables(t, b.db, " ON DELETE RESTRICT ON UPDATE RESTRICT")
			want := liteorm.Violation{Table: "vio_items", Constraint: "vio_owner"}
			switch b.id {
			case conformance.BackendSQLite:
				want = liteorm.Violation{}
			case conformance.BackendMySQL, conformance.BackendMariaDB:
				want.Columns = []string{"owner_id"}
			}
			for _, stmt := range []string{"DELETE FROM vio_owners WHERE id = 1", "UPDATE vio_owners SET id = 2 WHERE id = 1"} {
				_, err := b.db.ExecContext(t.Context(), stmt)
				if got, ok := liteorm.ViolationOf(err); !ok || !errors.Is(err, liteorm.ErrForeignKey) || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: %+v, %v; want %+v (%v)", stmt, got, ok, want, err)
				}
			}
		})
	}
}

// TestViolationOfCommit: the names are there when the constraint is checked by the COMMIT.
func TestViolationOfCommit(t *testing.T) {
	for _, b := range liveBackends(t) {
		want := liteorm.Violation{Table: "vio_items", Constraint: "vio_owner"}
		switch b.id {
		case conformance.BackendPostgres:
		case conformance.BackendSQLite:
			want = liteorm.Violation{}
		default:
			continue // no deferred constraints
		}
		t.Run(string(b.id), func(t *testing.T) {
			vioTables(t, b.db, " DEFERRABLE INITIALLY DEFERRED")
			err := liteorm.Transaction(t.Context(), b.db, func(tx *liteorm.BoundTx) error {
				if err := orm.NewRepo[vioItem](tx).Create(t.Context(), &vioItem{ID: 4, Owner: 9, Name: "o", N: new(int64(1))}); err != nil {
					t.Error("the insert:", err)
				}
				return nil
			})
			if got, ok := liteorm.ViolationOf(err); !ok || !errors.Is(err, liteorm.ErrForeignKey) || !reflect.DeepEqual(got, want) {
				t.Errorf("%+v, %v; want %+v (%v)", got, ok, want, err)
			}
		})
	}
}

// TestViolationOfOddNames: a name is reported as it is, or not at all.
func TestViolationOfOddNames(t *testing.T) {
	const table, column, index, check = "vio o'd", "c, d.e'f", "ix'a. b", "ck'x y"
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			q := func(name string) string { return string(b.db.Dialect().QuoteIdent(nil, name)) }
			dropTables(t, b.db, q(table))
			t.Cleanup(func() { dropTables(t, b.db, q(table)) })
			exec := func(stmt string) error {
				_, err := b.db.ExecContext(t.Context(), stmt)
				return err
			}
			for _, stmt := range []string{
				"CREATE TABLE " + q(table) + " (id INT NOT NULL PRIMARY KEY, " + q(column) + " INT NOT NULL, CONSTRAINT " + q(check) + " CHECK (" + q(column) + " > 0))",
				"CREATE UNIQUE INDEX " + q(index) + " ON " + q(table) + " (" + q(column) + ")",
				"INSERT INTO " + q(table) + " VALUES (1, 1)",
			} {
				if err := exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range []struct {
				values string
				want   liteorm.Violation
				told   map[conformance.BackendID]bool // where a name must be reported
			}{
				{"2, 1", liteorm.Violation{Table: table, Constraint: index}, map[conformance.BackendID]bool{conformance.BackendPostgres: true, conformance.BackendMSSQL: true}},
				{"2, NULL", liteorm.Violation{Table: table, Columns: []string{column}}, map[conformance.BackendID]bool{conformance.BackendPostgres: true, conformance.BackendMySQL: true, conformance.BackendMariaDB: true, conformance.BackendMSSQL: true}},
				{"2, 0", liteorm.Violation{Table: table, Constraint: check, Columns: []string{column}}, map[conformance.BackendID]bool{conformance.BackendPostgres: true, conformance.BackendMySQL: true, conformance.BackendMariaDB: true, conformance.BackendMSSQL: true}},
			} {
				err := exec("INSERT INTO " + q(table) + " VALUES (" + c.values + ")")
				got, ok := liteorm.ViolationOf(err)
				if !ok || got.Table != "" && got.Table != c.want.Table || got.Constraint != "" && got.Constraint != c.want.Constraint ||
					got.Columns != nil && !reflect.DeepEqual(got.Columns, c.want.Columns) {
					t.Errorf("%s: %+v, %v; want %+v or less (%v)", c.values, got, ok, c.want, err)
				}
				if c.told[b.id] && got.Constraint == "" && got.Columns == nil {
					t.Errorf("%s: nothing reported (%v)", c.values, err)
				}
			}
			if b.db.Dialect().Features().Has(dialect.FeatFunctionalIndex) {
				expr := "ABS(" + q(column) + ")"
				if err := exec("CREATE UNIQUE INDEX vio_abs ON " + q(table) + " (" + map[bool]string{true: "(" + expr + ")", false: expr}[b.id == conformance.BackendMySQL] + ")"); err != nil {
					t.Fatal(err)
				}
				if err := exec("DROP INDEX " + q(index) + map[bool]string{true: " ON " + q(table)}[b.id == conformance.BackendMySQL]); err != nil {
					t.Fatal(err)
				}
				err := exec("INSERT INTO " + q(table) + " VALUES (2, 1)")
				if got, ok := liteorm.ViolationOf(err); !ok || got.Constraint != "vio_abs" || got.Table != "" && got.Table != table {
					t.Errorf("an index on an expression: %+v, %v (%v)", got, ok, err)
				}
			}
		})
	}
}

// TestExclusionViolation: a row that overlaps another one breaks an exclusion constraint.
func TestExclusionViolation(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendPostgres {
			continue // no other database has them
		}
		dropTables(t, b.db, "vio_bookings")
		t.Cleanup(func() { dropTables(t, b.db, "vio_bookings") })
		if _, err := b.db.ExecContext(t.Context(), "CREATE TABLE vio_bookings (id INT PRIMARY KEY, during INT4RANGE, CONSTRAINT vio_free EXCLUDE USING gist (during WITH &&))"); err != nil {
			t.Fatal(err)
		}
		book := func(id, from, to int64) error {
			_, err := b.db.ExecContext(t.Context(), "INSERT INTO vio_bookings VALUES ($1, int4range($2, $3))", id, from, to)
			return err
		}
		if err := errors.Join(book(1, 1, 5), book(2, 5, 9)); err != nil {
			t.Fatal(err)
		}
		err := book(3, 4, 6)
		want := liteorm.Violation{Table: "vio_bookings", Constraint: "vio_free"}
		if got, ok := liteorm.ViolationOf(err); !ok || !errors.Is(err, liteorm.ErrExclusion) || errors.Is(err, liteorm.ErrUnique) || !reflect.DeepEqual(got, want) {
			t.Errorf("%+v, %v; want %+v and ErrExclusion (%v)", got, ok, want, err)
		}
	}
}

// TestViolationOfAddedConstraint: a unique constraint that can't be added, because rows share
// a value, is a unique violation.
func TestViolationOfAddedConstraint(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // it can't add one
		}
		t.Run(string(b.id), func(t *testing.T) {
			vioTables(t, b.db, "")
			if _, err := b.db.ExecContext(t.Context(), "INSERT INTO vio_owners (id, a, b) VALUES (2, 1, 3)"); err != nil {
				t.Fatal(err)
			}
			want := liteorm.Violation{Table: "vio_owners", Constraint: "vio_a"}
			if b.id == conformance.BackendMariaDB {
				want.Table = ""
			}
			_, err := b.db.ExecContext(t.Context(), "ALTER TABLE vio_owners ADD CONSTRAINT vio_a UNIQUE (a)")
			if got, ok := liteorm.ViolationOf(err); !ok || !errors.Is(err, liteorm.ErrUnique) || !reflect.DeepEqual(got, want) {
				t.Errorf("%+v, %v; want %+v (%v)", got, ok, want, err)
			}
			if b.id != conformance.BackendMSSQL {
				return
			}
			_, err = b.db.ExecContext(t.Context(), "ALTER TABLE vio_owners ADD CONSTRAINT vio_text FOREIGN KEY (a) REFERENCES vio_items (name)")
			if _, ok := liteorm.ViolationOf(err); ok || err == nil {
				t.Errorf("a constraint refused for its types: %v", err)
			}
		})
	}
}
