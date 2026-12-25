package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// Types that store something else than their own kind.
type (
	vtCents  struct{ n int64 }       // an integer
	vtLevel  int                     // text, and an error for the zero value
	vtMillis time.Time               // an integer
	vtDoc    []byte                  // text that isn't short
	vtTags   []string                // text, handed over as bytes
	vtSum    [4]byte                 // bytes, and NULL for the zero value
	vtCount  struct{ sql.NullInt64 } // an integer or NULL
	vtDay    time.Time               // a date
)

func (v vtCents) Value() (driver.Value, error) { return v.n, nil }
func (v *vtCents) Scan(src any) error {
	var n sql.NullInt64
	err := n.Scan(src)
	v.n = n.Int64
	return err
}

func (v vtLevel) Value() (driver.Value, error) {
	if v < 1 {
		return nil, errors.New("no such level")
	}
	return "level " + strconv.Itoa(int(v)), nil
}
func (v *vtLevel) Scan(src any) error {
	var s sql.NullString
	if err := s.Scan(src); err != nil {
		return err
	}
	_, err := fmt.Sscanf(s.String, "level %d", (*int)(v))
	return err
}

func (v vtMillis) Value() (driver.Value, error) { return time.Time(v).UnixMilli(), nil }
func (v *vtMillis) Scan(src any) error {
	var n sql.NullInt64
	err := n.Scan(src)
	*v = vtMillis(time.UnixMilli(n.Int64).UTC())
	return err
}

func (v vtDoc) Value() (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	return string(v), nil
}
func (v *vtDoc) Scan(src any) error {
	var s sql.NullString
	err := s.Scan(src)
	*v = vtDoc(s.String)
	return err
}

func (v vtTags) Value() (driver.Value, error) { return json.Marshal([]string(v)) }
func (v *vtTags) Scan(src any) error {
	var s sql.NullString
	if err := s.Scan(src); err != nil {
		return err
	}
	return json.Unmarshal([]byte(s.String), (*[]string)(v))
}

func (v vtSum) Value() (driver.Value, error) {
	if v == (vtSum{}) {
		return nil, nil
	}
	return v[:], nil
}
func (v *vtSum) Scan(src any) error {
	b, ok := src.([]byte)
	if !ok || copy(v[:], b) != len(v) {
		return fmt.Errorf("not a sum: %v", src)
	}
	return nil
}

func (vtDay) GormDataType() string { return "date" }
func (v vtDay) Value() (driver.Value, error) {
	return time.Time(v), nil
}
func (v *vtDay) Scan(src any) error {
	var at sql.NullTime
	err := at.Scan(src)
	*v = vtDay(at.Time)
	return err
}

type vtRow[T any] struct {
	ID int64 `orm:"id,pk,noauto"`
	V  T     `orm:"v"`
	P  *T    `orm:"p"`
}

// TableName is another for each T: a server keeps the plan of a statement, which another
// table of the same name would not fit.
func (vtRow[T]) TableName() string {
	return "vt_" + strings.ToLower(strings.TrimPrefix(reflect.TypeFor[T]().Name(), "vt"))
}

// vtCheck writes, reads, sorts and compares vals, which are in ascending order, the second
// smaller as text than the first where that is another order.
func vtCheck[T any](t *testing.T, db *liteorm.DB, class string, vals ...T) {
	t.Helper()
	ctx, table := context.Background(), vtRow[T]{}.TableName()
	dropTables(t, db, table)
	t.Cleanup(func() { dropTables(t, db, table) })
	if err := orm.AutoMigrate[vtRow[T]](ctx, db); err != nil {
		t.Fatal(err)
	}
	cols, err := orm.IntrospectColumns(ctx, db, table)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cols[1:] {
		if typ := strings.ToLower(c.Type); !strings.Contains(class, " "+strings.Split(typ, "(")[0]+" ") {
			t.Errorf("the column %s is a %s, want one of%s", c.Name, typ, class)
		}
	}
	noChange[vtRow[T]](t, db)
	vtUse(t, db, vals...)
}

func vtUse[T any](t *testing.T, db *liteorm.DB, vals ...T) {
	t.Helper()
	ctx := context.Background()
	repo := orm.NewRepo[vtRow[T]](db)
	for _, i := range []int{2, 0, 1} {
		row := vtRow[T]{ID: int64(i), V: vals[i]}
		if i != 1 {
			row.P = &vals[i]
		}
		if err := repo.Create(ctx, &row); err != nil {
			t.Fatal(err)
		}
	}
	v, p := query.Col[T]("v"), query.Col[T]("p")
	rows, err := query.Select[vtRow[T]](db).OrderBy(query.Asc(v)).All(ctx)
	if err != nil || len(rows) != len(vals) {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for i, row := range rows {
		if row.ID != int64(i) || !reflect.DeepEqual(row.V, vals[i]) || (row.P == nil) != (i == 1) || row.P != nil && !reflect.DeepEqual(*row.P, vals[i]) {
			t.Errorf("row %d in order is %d with %v, want %v", i, row.ID, row.V, vals[i])
		}
	}
	for name, c := range map[string]struct {
		p    query.Predicate
		want int64
	}{
		"v = 1": {v.Eq(vals[1]), 1}, "v > 0": {v.Gt(vals[0]), 2}, "v in": {v.In(vals[0], vals[2]), 2},
		"p = 2": {p.Eq(vals[2]), 1}, "p is null": {p.IsNull(), 1},
	} {
		if n, err := repo.Filter(c.p).Count(ctx); err != nil || n != c.want {
			t.Errorf("%s finds %d rows, %v; want %d", name, n, err, c.want)
		}
	}
	if _, err := query.Update[vtRow[T]](db).Set(v.To(vals[2]), query.Col[*T]("p").To(nil)).Filter(query.Col[int64]("id").Eq(0)).Exec(ctx); err != nil {
		t.Error(err)
	}
	if got, err := repo.Get(ctx, 0); err != nil || got.P != nil || !reflect.DeepEqual(got.V, vals[2]) {
		t.Errorf("after the update the row has %v, %v", got.V, err)
	}
}

const (
	vtIntegers = " integer bigint "
	vtTexts    = " text varchar longtext nvarchar "
	vtBytes    = " blob bytea longblob varbinary "
)

// TestColumnFollowsValue: the column of a type is the one of what its Value method
// returns, so the values can be written, and sort and compare as what they are.
func TestColumnFollowsValue(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2024, 5, d, 0, 0, 0, 0, time.UTC) }
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Run("struct of an integer", func(t *testing.T) { vtCheck(t, b.db, vtIntegers, vtCents{9}, vtCents{10}, vtCents{100}) })
			t.Run("integer of text", func(t *testing.T) { vtCheck(t, b.db, vtTexts, vtLevel(1), vtLevel(2), vtLevel(3)) })
			t.Run("time of an integer", func(t *testing.T) {
				vtCheck(t, b.db, vtIntegers, vtMillis(time.UnixMilli(9).UTC()), vtMillis(time.UnixMilli(10).UTC()), vtMillis(day(1)))
			})
			t.Run("bytes of text", func(t *testing.T) {
				vtCheck(t, b.db, vtTexts, vtDoc(`{"a":"x\ny"}`), vtDoc(`{"b":1}`), vtDoc(strings.Repeat("ж", 5000)))
			})
			t.Run("text as bytes", func(t *testing.T) { vtCheck(t, b.db, vtTexts, vtTags{"a"}, vtTags{"b", "ж"}, vtTags{"c"}) })
			t.Run("array of bytes", func(t *testing.T) {
				vtCheck(t, b.db, vtBytes, vtSum{0, 0, 0xff, 1}, vtSum{0, 1}, vtSum{1})
			})
			t.Run("struct with Valid", func(t *testing.T) {
				n := func(n int64) vtCount { return vtCount{sql.NullInt64{Int64: n, Valid: true}} }
				vtCheck(t, b.db, vtIntegers, n(9), n(10), n(100))
			})
			t.Run("date", func(t *testing.T) { vtCheck(t, b.db, " date ", vtDay(day(1)), vtDay(day(2)), vtDay(day(10))) })
		})
	}
}

// TestColumnOfOldType: a table created when the column still followed the Go kind is used
// as before, and Diff reports its columns.
func TestColumnOfOldType(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendPostgres {
			continue // it never took an integer for a TEXT column
		}
		t.Run(string(b.id), func(t *testing.T) {
			text := map[conformance.BackendID]string{conformance.BackendMSSQL: "NVARCHAR(255)", conformance.BackendSQLite: "TEXT"}[b.id]
			if text == "" {
				text = "VARCHAR(255)"
			}
			dropTables(t, b.db, "vt_cents")
			t.Cleanup(func() { dropTables(t, b.db, "vt_cents") })
			if _, err := b.db.ExecContext(ctx, "CREATE TABLE vt_cents (id BIGINT PRIMARY KEY, v "+text+", p "+text+")"); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[vtRow[vtCents]](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[vtRow[vtCents]](ctx, b.db); err != nil || len(ch.Changed) != 2 {
				t.Errorf("Diff = %+v, %v; want both columns changed", ch.Changed, err)
			}
			vtUse(t, b.db, vtCents{10}, vtCents{20}, vtCents{30})
		})
	}
}

// vtLabels names its own column types.
type vtLabels map[string]string

func (vtLabels) ColumnTypes() dialect.ColumnTypes {
	return dialect.ColumnTypes{Postgres: "JSONB", MySQL: "JSON", SQLServer: "VARCHAR(100)"}
}

func (v vtLabels) Value() (driver.Value, error) { return json.Marshal(map[string]string(v)) }
func (v *vtLabels) Scan(src any) error {
	var s sql.NullString
	if err := s.Scan(src); err != nil {
		return err
	}
	return json.Unmarshal([]byte(s.String), (*map[string]string)(v))
}

type vtNamed struct {
	ID     int64
	Labels vtLabels           `orm:"labels"`
	Ptr    *vtLabels          `orm:"ptr"`
	Null   sql.Null[vtLabels] `orm:"null_col"`
	Tagged vtLabels           `orm:"tagged,type:VARCHAR(200)"`
	Coded  vtLabels           `orm:"coded,codec:gob"`
}

func (vtNamed) TableName() string { return "vt_named" }

// TestColumnTypesMethod: a type names the type of its columns for each database, a type:
// option and a codec come first.
func TestColumnTypesMethod(t *testing.T) {
	ctx := context.Background()
	want := map[conformance.BackendID][3]string{
		conformance.BackendSQLite: {"text", "varchar(200)", "blob"}, conformance.BackendPostgres: {"jsonb", "character varying", "bytea"},
		conformance.BackendMySQL: {"json", "varchar(200)", "longblob"}, conformance.BackendMariaDB: {"longtext", "varchar(200)", "longblob"},
		conformance.BackendMSSQL: {"varchar(100)", "varchar(200)", "varbinary"},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "vt_named")
			t.Cleanup(func() { dropTables(t, b.db, "vt_named") })
			if err := orm.AutoMigrate[vtNamed](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			cols, err := orm.IntrospectColumnsFull(ctx, b.db, "vt_named")
			if err != nil {
				t.Fatal(err)
			}
			w := want[b.id]
			for i, typ := range []string{w[0], w[0], w[0], w[1], w[2]} {
				if got := strings.ToLower(cols[i+1].Type); got != typ {
					t.Errorf("%s is a %s, want %s", cols[i+1].Name, got, typ)
				}
			}
			noChange[vtNamed](t, b.db)
			l := vtLabels{"a": "b"}
			row := vtNamed{Labels: l, Ptr: &l, Null: sql.Null[vtLabels]{V: l, Valid: true}, Tagged: l, Coded: l}
			repo := orm.NewRepo[vtNamed](b.db)
			if err := repo.Create(ctx, &row); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, row.ID); err != nil || !reflect.DeepEqual(got, row) {
				t.Errorf("read %+v, %v; want %+v", got, err, row)
			}
		})
	}
}

type vtGormJSON struct{ s string }

func (vtGormJSON) GormDBDataType(any, any) string { return "JSONB" }
func (v vtGormJSON) Value() (driver.Value, error) { return v.s, nil }

type vtGorm struct {
	ID    int64
	Doc   vtGormJSON
	Typed vtGormJSON `gorm:"type:VARCHAR(20)"`
	Day   vtDay
}

func (vtGorm) TableName() string { return "vt_gorm" }

// TestGormTypeIsNamed: a column whose Go type names its type in gorm's way alone is
// created, with a warning, once.
func TestGormTypeIsNamed(t *testing.T) {
	ctx := context.Background()
	var log bytes.Buffer
	for _, b := range liveBackendsWith(t, t.TempDir()+"/g.db", liteorm.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))) {
		dropTables(t, b.db, "vt_gorm")
		t.Cleanup(func() { dropTables(t, b.db, "vt_gorm") })
		log.Reset()
		for range 2 {
			if err := orm.AutoMigrate[vtGorm](ctx, b.db); err != nil {
				t.Fatal(err)
			}
		}
		if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "column=doc") || !strings.Contains(got, "method=GormDBDataType") {
			t.Errorf("%s logged %q, want one warning about doc", b.id, got)
		}
	}
}
