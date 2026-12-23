package conformance_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The tag and schema-inference scenarios: a migration-only skip is a column
// AutoMigrate leaves alone, a codec field of struct type is a column, and a
// generic sql.Null[T] gets the column type of T.

// TsNoMig has two fields AutoMigrate never creates: one tagged with the orm
// option, one with gorm's migration-only skip. A gorm-skipped field is no
// column at all.
type TsNoMig struct {
	ID      int64
	Name    string
	Legacy  string `gorm:"column:legacy;-:migration"`
	Extra   string `orm:"extra,nomigrate"`
	Ignored string `gorm:"-"`
}

func (TsNoMig) TableName() string { return "ts_nomig" }

type TsAddr struct {
	Line string `json:"line"`
	City string `json:"city"`
}

// TsCodec stores struct-typed fields through the json codec.
type TsCodec struct {
	ID    int64
	One   TsAddr   `orm:"one,codec:json"`
	Ptr   *TsAddr  `orm:"ptr,codec:json"`
	Many  []TsAddr `orm:"many,codec:json"`
	GormS TsAddr   `gorm:"column:gorm_one;serializer:json"`
	GormL []TsAddr `gorm:"column:gorm_many;serializer:json"`
}

func (TsCodec) TableName() string { return "ts_codec" }

// TsNull has a generic sql.Null[T] for each common T, with no type: override.
type TsNull struct {
	ID   int64
	I64  sql.Null[int64]
	Str  sql.Null[string]
	When sql.Null[time.Time]
	F64  sql.Null[float64]
	Flag sql.Null[bool]
}

func (TsNull) TableName() string { return "ts_null" }

// TsCodecNum stores encoded numbers in columns of a declared type: JSON, which
// SQLite keeps as a number, and a 32-bit integer.
type TsCodecNum struct {
	ID    int64
	Count int       `orm:"cnt,type:json,codec:json"`
	Ratio float64   `orm:"ratio,type:json,codec:json"`
	Any   any       `orm:"anyval,type:json,codec:json"`
	Seen  time.Time `orm:"seen,type:int,codec:unixtime"`
}

func (TsCodecNum) TableName() string { return "ts_codec_num" }

var tagSchemaTables = []string{"ts_nomig", "ts_codec", "ts_codec_num", "ts_null"}

func TestTagSchemaSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "tags.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tagSchemaScenarios(t, db)
}

func TestTagSchemaPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres tag and schema scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tagSchemaScenarios(t, db)
}

func TestTagSchemaMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL tag and schema scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tagSchemaScenarios(t, db)
}

func TestTagSchemaMariaDB(t *testing.T) {
	tagSchemaScenarios(t, openMariaDB(t))
}

func TestTagSchemaMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server tag and schema scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tagSchemaScenarios(t, db)
}

func tagSchemaScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range tagSchemaTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("NoMigrateColumns", func(t *testing.T) { noMigrateColumns(t, db) })
	t.Run("CodecStructColumns", func(t *testing.T) { codecStructColumns(t, db) })
	t.Run("CodecNumbers", func(t *testing.T) { codecNumbers(t, db) })
	t.Run("GenericNullColumns", func(t *testing.T) { genericNullColumns(t, db) })
}

func liveColumns(t *testing.T, db *liteorm.DB, table string) map[string]bool {
	t.Helper()
	cols, err := orm.IntrospectColumns(context.Background(), db, table)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, c := range cols {
		out[strings.ToLower(c.Name)] = true
	}
	return out
}

func noMigrateColumns(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	if err := orm.AutoMigrate[TsNoMig](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	cols := liveColumns(t, db, "ts_nomig")
	for _, c := range []string{"legacy", "extra", "ignored"} {
		if cols[c] {
			t.Errorf("AutoMigrate created column %s", c)
		}
	}
	if !cols["name"] {
		t.Fatalf("AutoMigrate did not create name: %v", cols)
	}
	// The columns are managed outside AutoMigrate; once they exist the field
	// reads and writes them, and neither AutoMigrate nor Diff touches them.
	for _, c := range []string{"legacy", "extra"} {
		if _, err := db.ExecContext(ctx, "ALTER TABLE ts_nomig ADD "+c+" VARCHAR(100)"); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrate[TsNoMig](ctx, db); err != nil {
		t.Fatalf("automigrate over the managed columns: %v", err)
	}
	ch, err := orm.Diff[TsNoMig](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Empty() {
		t.Errorf("Diff = %+v, want no changes", ch)
	}
	up, _, err := orm.GenerateMigration[TsNoMig](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if up != "" {
		t.Errorf("GenerateMigration up = %q, want empty", up)
	}

	repo := orm.NewRepo[TsNoMig](db)
	row := &TsNoMig{Name: "a", Legacy: "old", Extra: "more", Ignored: "dropped"}
	if err := repo.Create(ctx, row); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := repo.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Legacy != "old" || got.Extra != "more" || got.Ignored != "" {
		t.Errorf("orm read = %+v", got)
	}
	got.Legacy, got.Extra = "older", "less"
	if err := repo.Update(ctx, &got); err != nil {
		t.Fatalf("update: %v", err)
	}
	rows, err := query.Select[TsNoMig](db).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Legacy != "older" || rows[0].Extra != "less" {
		t.Errorf("query read = %+v", rows)
	}
}

func codecStructColumns(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	if err := orm.AutoMigrate[TsCodec](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	cols := liveColumns(t, db, "ts_codec")
	for _, c := range []string{"one", "ptr", "many", "gorm_one", "gorm_many"} {
		if !cols[c] {
			t.Errorf("AutoMigrate did not create %s: %v", c, cols)
		}
	}
	in := TsCodec{
		One:   TsAddr{"1 Main", "Oslo"},
		Ptr:   &TsAddr{"2 Side", "Rome"},
		Many:  []TsAddr{{"3 Hill", "Lima"}, {"4 Dale", "Kyiv"}},
		GormS: TsAddr{"5 Lane", "Bern"},
		GormL: []TsAddr{{"6 Road", "Riga"}},
	}
	repo := orm.NewRepo[TsCodec](db)
	if err := repo.Create(ctx, &in); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := repo.Get(ctx, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("orm read = %+v, want %+v", got, in)
	}
	rows, err := query.Select[TsCodec](db).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0], in) {
		t.Errorf("query read = %+v, want %+v", rows, in)
	}
}

func codecNumbers(t *testing.T, db *liteorm.DB) {
	if !db.Dialect().Features().Has(dialect.FeatJSON) {
		t.Skip("no JSON column type")
	}
	ctx := context.Background()
	if err := orm.AutoMigrate[TsCodecNum](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	in := TsCodecNum{Count: 5, Ratio: 2.5, Any: float64(-7), Seen: time.Date(2024, 3, 9, 10, 11, 12, 0, time.UTC)}
	repo := orm.NewRepo[TsCodecNum](db)
	if err := repo.Create(ctx, &in); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := repo.Get(ctx, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("orm read = %+v, want %+v", got, in)
	}
	rows, err := query.Select[TsCodecNum](db).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0], in) {
		t.Errorf("query read = %+v, want %+v", rows, in)
	}
}

func genericNullColumns(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	if err := orm.AutoMigrate[TsNull](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	when := time.Date(2024, 3, 9, 10, 11, 12, 0, time.UTC)
	full := TsNull{
		I64:  sql.Null[int64]{V: 1 << 40, Valid: true},
		Str:  sql.Null[string]{V: "x", Valid: true},
		When: sql.Null[time.Time]{V: when, Valid: true},
		F64:  sql.Null[float64]{V: 2.5, Valid: true},
		Flag: sql.Null[bool]{V: true, Valid: true},
	}
	repo := orm.NewRepo[TsNull](db)
	empty := TsNull{}
	if err := repo.Create(ctx, &full); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := repo.Create(ctx, &empty); err != nil {
		t.Fatalf("create nulls: %v", err)
	}
	got, err := repo.Get(ctx, full.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.I64 != full.I64 || got.Str != full.Str || got.F64 != full.F64 || got.Flag != full.Flag ||
		!got.When.Valid || !got.When.V.Equal(when) {
		t.Errorf("read = %+v, want %+v", got, full)
	}
	// The columns are typed: a numeric comparison filters on the int64 column.
	n, err := query.Select[TsNull](db).Where("i64 > ?", int64(1<<39)).Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("count i64 > 2^39 = %d, want 1", n)
	}
	gotEmpty, err := repo.Get(ctx, empty.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotEmpty.I64.Valid || gotEmpty.Str.Valid || gotEmpty.When.Valid || gotEmpty.F64.Valid || gotEmpty.Flag.Valid {
		t.Errorf("null row read = %+v", gotEmpty)
	}
}
