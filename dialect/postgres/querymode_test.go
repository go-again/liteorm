package postgres_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// queryModes are pgx's query modes; the first is its default.
var queryModes = []string{"cache_statement", "cache_describe", "exec", "simple_protocol"}

type (
	modeBytes  []byte
	modeStatus string // whose String isn't what a column holds
	modeColor  int
	modeTags   []string // stored as JSON in bytes
)

func (s modeStatus) String() string { return "status " + string(s) }
func (modeColor) String() string    { return "red" }

func (v modeTags) Value() (driver.Value, error) { return json.Marshal([]string(v)) }
func (v *modeTags) Scan(src any) error {
	switch s := src.(type) {
	case string:
		return json.Unmarshal([]byte(s), v)
	case []byte:
		return json.Unmarshal(s, v)
	}
	return fmt.Errorf("a %T", src)
}

// TestValuesInEveryQueryMode: a value is stored, found and read back alike in each query
// mode of pgx, whatever type the column has. In two of them pgx doesn't know that type.
func TestValuesInEveryQueryMode(t *testing.T) {
	berlin := time.FixedZone("Berlin", 2*60*60)
	midnight := time.Date(2026, 7, 2, 0, 0, 0, 0, berlin)
	id := [16]byte{1, 0xff, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, '\\'}
	const idText = "01ff0304-0506-0708-090a-0b0c0d0e0f5c"
	quoted := json.RawMessage(`{"a": "\"x\" \\ é"}`)
	f := float32(0.1)
	cases := []struct {
		column string
		value  any
		stored string
		noRead bool // the value isn't read back as it is
	}{
		{"text", []byte(quoted), string(quoted), false},
		{"varchar(50)", modeBytes("a"), "a", false},
		{"text", []byte{}, "", false},
		{"text", quoted, string(quoted), false},
		{"text", modeTags{"a", "b"}, `["a","b"]`, false},
		{"json", modeTags{"a", "b"}, `["a","b"]`, false},
		{"json", []byte(quoted), string(quoted), false},
		{"jsonb", []byte(quoted), string(quoted), false},
		{"jsonb", sql.Null[[]byte]{V: []byte(quoted), Valid: true}, string(quoted), false},
		{"jsonb", map[string]any{"a": "b"}, `{"a": "b"}`, false},
		{"jsonb", []int{}, `[]`, false},
		{"bytea", []byte{0, 0xff, '\\'}, `\x00ff5c`, false},
		{"bytea", modeBytes(`{"a"}`), `\x7b2261227d`, false},
		{"text[]", [][]byte{[]byte("a"), []byte(`\`)}, `{a,"\\"}`, false},
		{"text[]", []string{"a", `"b"`}, `{a,"\"b\""}`, false},
		{"text[]", []sql.NullString{{String: "a", Valid: true}, {}}, `{a,NULL}`, false},
		{"int4[]", [2]int{1, 2}, `{1,2}`, false},
		{"float8[]", []float32{f}, `{0.10000000149011612}`, false},
		{"uuid", id[:], idText, false},
		{"uuid", id, idText, false},
		{"uuid", modeBytes(id[:]), idText, false},
		{"uuid", pgtype.UUID{Bytes: id, Valid: true}, idText, false},
		{"inet", net.IPv4(10, 0, 0, 9).To4(), "10.0.0.9/32", false},
		{"inet", netip.MustParseAddr("10.0.0.9"), "10.0.0.9/32", false},
		{"text", netip.MustParseAddr("10.0.0.9"), "10.0.0.9", true},
		{"macaddr", net.HardwareAddr{0, 1, 2, 3, 4, 5}, "00:01:02:03:04:05", false},
		{"bytea", net.IPv4(10, 0, 0, 9).To4(), `\x0a000009`, false},
		{"float4", f, "0.1", false},
		{"float8", f, "0.10000000149011612", false},
		{"float8", &f, "0.10000000149011612", true},
		{"numeric", f, "0.10000000149011612", false},
		{"numeric", 0.1, "0.1", false},
		{"interval", 36 * time.Hour, "36:00:00", false},
		{"bigint", 36 * time.Hour, "129600000000000", false},
		{"date", midnight, "2026-07-02", true},
		{"time", midnight, "00:00:00", true},
		{"timestamp", midnight, "2026-07-01 22:00:00", true},
		{"timestamptz", midnight, "2026-07-01 22:00:00+00", true},
		{"jsonb", midnight, `"2026-07-02T00:00:00+02:00"`, true},
		{"date[]", []time.Time{midnight}, "{2026-07-02}", true},
		{"text", modeStatus("open"), "open", false},
		{"int", modeColor(2), "2", false},
		{"text", modeColor(2), "red", true},
		{"bool", true, "true", false},
		{"numeric", int64(1 << 60), "1152921504606846976", false},
		{"jsonb", 2.5, "2.5", false},
		{"text", (*string)(nil), "", true},
		{"jsonb", []byte(nil), "", true},
	}
	for _, mode := range queryModes {
		t.Run(mode, func(t *testing.T) {
			ctx, db := t.Context(), openWith(t, mode)
			if _, err := db.ExecContext(ctx, "SET TimeZone = 'UTC'"); err != nil {
				t.Fatal(err)
			}
			for i, c := range cases {
				name := fmt.Sprintf("%s of %T", c.column, c.value)
				table := fmt.Sprintf("pg_mode_values_%d", i)
				mustExec(t, db, "DROP TABLE IF EXISTS "+table)
				mustExec(t, db, "CREATE TABLE "+table+" (id INT PRIMARY KEY, v "+c.column+")")
				t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE "+table) })
				if _, err := db.ExecContext(ctx, "INSERT INTO "+table+" (id, v) VALUES (1, $1)", c.value); err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				var back int
				if err := db.QueryRowContext(ctx, "INSERT INTO "+table+" (id, v) VALUES (2, $1) RETURNING id", c.value).Scan(&back); err != nil {
					t.Errorf("%s with RETURNING: %v", name, err)
				}
				if _, err := db.ExecContext(ctx, "INSERT INTO "+table+" (id) VALUES (3)"); err != nil {
					t.Error(err)
				}
				if _, err := db.ExecContext(ctx, "UPDATE "+table+" SET v = $1 WHERE id = $2", c.value, 3); err != nil {
					t.Errorf("%s in an UPDATE: %v", name, err)
				}
				var stored string
				var rows int
				if err := db.QueryRowContext(ctx, "SELECT coalesce(min(v::text), ''), count(*) FROM "+table+" GROUP BY v::text").Scan(&stored, &rows); err != nil || stored != c.stored || rows != 3 {
					t.Errorf("%s: %d rows with %s, %v; want 3 with %s", name, rows, stored, err, c.stored)
				}
				if c.column != "json" && c.stored != "" {
					if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE v = $1", c.value).Scan(&rows); err != nil || rows != 3 {
						t.Errorf("%s: a filter found %d rows, %v", name, rows, err)
					}
				}
				if c.noRead {
					continue
				}
				got := reflect.New(reflect.TypeOf(c.value))
				if err := db.QueryRowContext(ctx, "SELECT v FROM "+table+" WHERE id = 1").Scan(got.Interface()); err != nil || !reflect.DeepEqual(got.Elem().Interface(), c.value) && fmt.Sprint(got.Elem()) != fmt.Sprint(c.value) {
					t.Errorf("%s: read %v, %v; want %v", name, got.Elem(), err, c.value)
				}
			}
		})
	}
}

// modeRow has a field of each kind that depends on the type of its column.
type modeRow struct {
	ID    int64             `orm:"id,pk,noauto"`
	Tags  modeTags          `orm:"tags,type:text"`
	Doc   json.RawMessage   `orm:"doc,type:jsonb"`
	Key   []byte            `orm:"key,type:uuid"`
	Maybe *[]byte           `orm:"maybe,type:uuid"`
	Day   time.Time         `orm:"day,type:date"`
	Names []string          `orm:"names,type:text[]"`
	Took  time.Duration     `orm:"took,type:interval"`
	Attrs map[string]string `orm:"attrs,type:jsonb,codec:json"`
	Seen  time.Time         `orm:"seen"`
}

func (modeRow) TableName() string { return "pg_mode_rows" }

// TestModelsInEveryQueryMode: models are stored and found alike in each query mode, in a
// transaction of LiteORM's or of other code, on a pinned connection and with COPY.
func TestModelsInEveryQueryMode(t *testing.T) {
	seen := time.Date(2026, 7, 2, 1, 30, 0, 0, time.FixedZone("Berlin", 2*60*60))
	key := []byte{1, 0xff, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	row := func(id int64) modeRow {
		return modeRow{ID: id, Tags: modeTags{`a"\`}, Doc: json.RawMessage(`{"a": "\"\\"}`), Key: key, Maybe: &key,
			Day: seen, Names: []string{"x", "y,z"}, Took: 24 * time.Hour, Attrs: map[string]string{"k": `"`}, Seen: seen}
	}
	for _, mode := range queryModes {
		t.Run(mode, func(t *testing.T) {
			ctx, db := t.Context(), openWith(t, mode)
			drop := func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE IF EXISTS pg_mode_rows") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[modeRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			create := func(sess liteorm.Session, id int64) error {
				r := row(id)
				if err := orm.NewRepo[modeRow](sess).Create(ctx, &r); err != nil {
					return err
				}
				r.Doc = nil
				if err := orm.NewRepo[modeRow](sess).Update(ctx, &r); err != nil {
					return err
				}
				r = row(id)
				return orm.NewRepo[modeRow](sess).Upsert(ctx, &r, query.OnConflict("id").DoUpdate("doc"))
			}
			if err := create(db, 1); err != nil {
				t.Fatal(err)
			}
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error { return create(tx, 2) })
			}); err != nil {
				t.Errorf("in a transaction: %v", err)
			}
			if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
				return liteorm.Transaction(ctx, p, func(tx *liteorm.BoundTx) error { return create(tx, 3) })
			}); err != nil {
				t.Errorf("on a pinned connection: %v", err)
			}
			pool, _ := postgres.Pool(db)
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				wrapped, err := postgres.WrapTx(db, tx)
				if err != nil {
					return err
				}
				return create(wrapped, 4)
			}); err != nil {
				t.Errorf("in a transaction of other code: %v", err)
			}
			if err := query.NewRepo[modeRow](db).InsertMany(ctx, []modeRow{row(5), row(6)}); err != nil {
				t.Errorf("with COPY: %v", err)
			}

			var stored string
			if err := db.QueryRowContext(ctx, `SELECT string_agg(DISTINCT concat_ws(' ', tags, doc, key, maybe, day, names, took, attrs, seen AT TIME ZONE 'UTC'), ' and ') || ' in ' || count(*) FROM pg_mode_rows`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			const id = "01ff0304-0506-0708-090a-0b0c0d0e0f10"
			if want := `["a\"\\"] {"a": "\"\\"} ` + id + " " + id + ` 2026-07-02 {x,"y,z"} 24:00:00 {"k": "\""} 2026-07-01 23:30:00 in 6`; stored != want {
				t.Errorf("stored %s\nwant   %s", stored, want)
			}
			rows := orm.NewRepo[modeRow](db)
			back, err := rows.Get(ctx, 1)
			if err != nil || !slices.Equal(back.Key, key) || back.Maybe == nil || !slices.Equal(*back.Maybe, key) || !slices.Equal(back.Tags, row(1).Tags) || back.Took != 24*time.Hour || !back.Seen.Equal(seen) {
				t.Errorf("read %+v, %v", back, err)
			}
			for name, p := range map[string]query.Predicate{
				"key":      query.Col[[]byte]("key").Eq(key),
				"keys":     query.Col[[]byte]("key").In(key, []byte{15: 1}),
				"day":      query.Col[time.Time]("day").Eq(seen),
				"interval": query.RawPredicate("now() - ?::interval < now()", 24*time.Hour),
				"tags":     query.Col[modeTags]("tags").Eq(row(1).Tags),
			} {
				if n, err := rows.Filter(p).Count(ctx); err != nil || n != 6 {
					t.Errorf("a filter on the %s found %d rows, %v; want 6", name, n, err)
				}
			}
			// NULL into a slice and into a pointer.
			if _, err := db.ExecContext(ctx, "UPDATE pg_mode_rows SET key = $1, maybe = $1 WHERE id = 1", nil); err != nil {
				t.Fatal(err)
			}
			if back, err := rows.Get(ctx, 1); err != nil || back.Key != nil || back.Maybe != nil {
				t.Errorf("read NULL as %v and %v, %v", back.Key, back.Maybe, err)
			}
		})
	}
}

// prepares counts the statements whose types pgx asks for.
type prepares struct{ n int }

func (p *prepares) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (p *prepares) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (p *prepares) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	p.n++
	return ctx
}
func (p *prepares) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

// TestTextModesAskForTypes: in the modes exec and simple_protocol only a statement with an
// argument that depends on the type asks for it, once, also without a cache of pgx's, and
// a column added meanwhile doesn't get in the way.
func TestTextModesAskForTypes(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the live Postgres tests")
	}
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol} {
		t.Run(strings.ReplaceAll(mode.String(), " ", "_"), func(t *testing.T) {
			ctx := t.Context()
			cfg, err := pgxpool.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			asked := new(prepares)
			cfg.MaxConns = 1
			cfg.ConnConfig.DefaultQueryExecMode = mode
			cfg.ConnConfig.DescriptionCacheCapacity = 0
			cfg.ConnConfig.Tracer = asked
			db, err := postgres.OpenConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mustExec(t, db, "DROP TABLE IF EXISTS pg_mode_asks")
			mustExec(t, db, "CREATE TABLE pg_mode_asks (id INT, doc TEXT)")
			defer func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE pg_mode_asks") }()
			text, n := "a", 3
			for range 3 {
				mustExec(t, db, "INSERT INTO pg_mode_asks VALUES ($1, $2)", 1, "a")
				mustExec(t, db, "INSERT INTO pg_mode_asks VALUES ($1, $2)", &n, &text)
				mustExec(t, db, "DELETE FROM pg_mode_asks WHERE id * 1.5 > $1 OR doc = $2", 7.5, nil)
			}
			if asked.n != 0 {
				t.Errorf("%d statements asked for types that their arguments don't need", asked.n)
			}
			const find = "SELECT * FROM pg_mode_asks WHERE doc = $1"
			for i := range 3 {
				rows, err := db.QueryContext(ctx, find, []byte("a"))
				if err != nil {
					t.Fatal(err)
				}
				cols, _ := rows.Columns()
				found := 0
				for rows.Next() {
					found++
				}
				if err := rows.Err(); err != nil || len(cols) != 2+i || found != 6 {
					t.Errorf("%d rows of %d columns, %v; want 6 of %d", found, len(cols), err, 2+i)
				}
				_ = rows.Close()
				mustExec(t, db, fmt.Sprintf("ALTER TABLE pg_mode_asks ADD COLUMN c%d INT DEFAULT 1", i))
			}
			if asked.n != 1 {
				t.Errorf("the same query asked for its types %d times, want once", asked.n)
			}
		})
	}
}
