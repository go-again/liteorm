package conformance_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// countedCalls counts the Value calls of every countedText.
var countedCalls int

// countedText is a text column whose Value stands for an expensive one, such as
// an encryption.
type countedText struct{ S string }

func (c countedText) Value() (driver.Value, error) {
	countedCalls++
	return c.S, nil
}

func (c *countedText) Scan(src any) error {
	switch v := src.(type) {
	case string:
		c.S = v
	case []byte:
		c.S = string(v)
	default:
		return errors.New("not text")
	}
	return nil
}

type valuerRow struct {
	ID   int64       `orm:"id,pk,noauto"`
	Body countedText `orm:"body"`
}

func (valuerRow) TableName() string { return "valuer_rows" }

// TestValuerIsCalledOncePerArgument: a statement calls Value once for each
// driver.Valuer it binds, on every backend and on every path to the driver.
func TestValuerIsCalledOncePerArgument(t *testing.T) {
	ctx := context.Background()
	// The first use of a type calls Value once more, to learn what its column stores.
	if _, err := orm.SchemaOf[valuerRow](); err != nil {
		t.Fatal(err)
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS valuer_rows",
				"CREATE TABLE valuer_rows (id BIGINT NOT NULL PRIMARY KEY, body VARCHAR(100) NOT NULL)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS valuer_rows") })

			row := func(id int64) valuerRow { return valuerRow{ID: id, Body: countedText{"text"}} }
			insert := func(sess liteorm.Session, id int64) error {
				r := row(id)
				return orm.NewRepo[valuerRow](sess).Create(ctx, &r)
			}
			for _, c := range []struct {
				path string
				want int
				run  func() error
			}{
				{"Create", 1, func() error { return insert(b.db, 1) }},
				{"Create in a transaction", 1, func() error {
					return liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return insert(tx, 2) })
				}},
				{"Create on a pinned handle", 1, func() error {
					return b.db.RunPinned(ctx, func(p *liteorm.DB) error { return insert(p, 3) })
				}},
				{"InsertMany", 3, func() error {
					return query.NewRepo[valuerRow](b.db).InsertMany(ctx, []valuerRow{row(4), row(5), row(6)})
				}},
				{"a filter", 1, func() error {
					n, err := query.Select[valuerRow](b.db).Where("body = ?", countedText{"text"}).Count(ctx)
					if err == nil && n != 6 {
						err = errors.New("the filter missed rows")
					}
					return err
				}},
				{"a pointer", 1, func() error {
					_, err := query.Select[valuerRow](b.db).Where("body = ?", &countedText{"text"}).Count(ctx)
					return err
				}},
			} {
				countedCalls = 0
				if err := c.run(); err != nil {
					t.Fatalf("%s: %v", c.path, err)
				}
				if countedCalls != c.want {
					t.Errorf("%s: Value called %d times, want %d", c.path, countedCalls, c.want)
				}
			}
		})
	}
}

var errNoValue = errors.New("no value to bind")

type failingValuer struct{}

func (failingValuer) Value() (driver.Value, error) { return nil, errNoValue }

// timeValuer binds a time in whatever zone it holds.
type timeValuer struct{ t time.Time }

func (v timeValuer) Value() (driver.Value, error) { return v.t, nil }

// TestValuerArguments: a nil pointer to a Valuer and a Valuer without a value
// store NULL, a Valuer's own error comes back from the statement, and a time in
// another zone is stored as its instant.
func TestValuerArguments(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("plus2", 2*60*60))
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			timeType := map[conformance.BackendID]string{
				conformance.BackendSQLite:   "DATETIME",
				conformance.BackendPostgres: "TIMESTAMPTZ",
				conformance.BackendMySQL:    "DATETIME",
				conformance.BackendMariaDB:  "DATETIME",
				conformance.BackendMSSQL:    "DATETIME2",
			}[b.id]
			execAll(t, b.db, "DROP TABLE IF EXISTS valuer_values",
				"CREATE TABLE valuer_values (id INT NOT NULL PRIMARY KEY, body VARCHAR(100) NULL, n INT NULL, made "+timeType+" NULL)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS valuer_values") })
			stmt := []byte("INSERT INTO valuer_values (id, body, n, made) VALUES (")
			for i := range 4 {
				if i > 0 {
					stmt = append(stmt, ", "...)
				}
				stmt = b.db.Dialect().AppendPlaceholder(stmt, i+1)
			}
			stmt = append(stmt, ')')
			insert := func(id int, body, n, made any) error {
				_, err := b.db.ExecContext(ctx, string(stmt), id, body, n, made)
				return err
			}
			if err := insert(1, (*countedText)(nil), sql.NullInt32{}, sql.NullTime{}); err != nil {
				t.Fatalf("NULL arguments: %v", err)
			}
			if err := insert(2, countedText{"x"}, sql.NullInt32{Int32: 7, Valid: true}, timeValuer{at}); err != nil {
				t.Fatal(err)
			}
			if err := insert(3, failingValuer{}, nil, nil); !errors.Is(err, errNoValue) {
				t.Errorf("a Valuer that fails: err = %v, want its own error", err)
			}

			got, err := query.Select[valuerValues](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 {
				t.Fatalf("%d rows, want 2", len(got))
			}
			if r := got[0]; r.Body.Valid || r.N.Valid || r.Made.Valid {
				t.Errorf("row of NULL arguments = %+v, want NULLs", r)
			}
			if r := got[1]; r.Body.String != "x" || r.N.Int64 != 7 || !r.Made.Time.Equal(at) {
				t.Errorf("row = %+v, want x, 7 and %v", r, at)
			}
		})
	}
}

type valuerValues struct {
	ID   int64 `orm:"id,pk,noauto"`
	Body sql.NullString
	N    sql.NullInt64
	Made sql.NullTime
}

func (valuerValues) TableName() string { return "valuer_values" }

// TestMSSQLValuerParameterTypes: SQL Server declares a parameter with the width
// of the sql.Null type it is given, NULL included.
func TestMSSQLValuerParameterTypes(t *testing.T) {
	db := openMSSQL(t)
	for _, c := range []struct {
		arg  any
		want string
	}{
		{sql.NullByte{Byte: 1, Valid: true}, "tinyint"},
		{sql.NullInt16{Int16: 1, Valid: true}, "smallint"},
		{sql.NullInt32{Int32: 1, Valid: true}, "int"},
		{sql.NullInt64{Int64: 1, Valid: true}, "bigint"},
		{sql.NullInt64{}, "bigint"},
		{sql.NullTime{}, "datetimeoffset"},
	} {
		// SQL_VARIANT_PROPERTY yields NULL for a NULL, so the type is read from
		// the column a SELECT INTO would create.
		var got string
		if err := db.QueryRowContext(t.Context(),
			"SELECT @p1 AS v INTO #valuer_param; SELECT t.name FROM tempdb.sys.columns c JOIN tempdb.sys.types t ON t.user_type_id = c.user_type_id WHERE c.object_id = OBJECT_ID('tempdb..#valuer_param')", c.arg).Scan(&got); err != nil {
			t.Errorf("%T: %v", c.arg, err)
			continue
		}
		if got != c.want {
			t.Errorf("%T %+v: parameter type %s, want %s", c.arg, c.arg, got, c.want)
		}
	}
}
