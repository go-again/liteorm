package conformance_test

import (
	"context"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/gen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// pgBooking is the struct gen.FromDB derives for pg_bookings, with a key the
// caller sets.
type pgBooking struct {
	ID     int64   `db:"id,pk,noauto"`
	Tags   string  `db:"tags"`
	Sizes  *string `db:"sizes"`
	Seats  string  `db:"seats"`
	Length *string `db:"length"`
	Host   string  `db:"host"`
	Net    *string `db:"net"`
}

func (pgBooking) TableName() string { return "pg_bookings" }

// TestPostgresTextFormColumns: array, range, interval and network-address
// columns generate string fields, which write and read the text Postgres prints
// for them on every path to the driver; typed destinations read the same
// columns.
func TestPostgresTextFormColumns(t *testing.T) {
	ctx := context.Background()
	backends := liveBackends(t)
	i := slices.IndexFunc(backends, func(b liveDB) bool { return b.id == conformance.BackendPostgres })
	if i < 0 {
		t.Skip("set LITEORM_PG_DSN to run the Postgres text-form scenario")
	}
	db := backends[i].db
	execAll(t, db, "DROP TABLE IF EXISTS pg_bookings",
		`CREATE TABLE pg_bookings (id BIGINT PRIMARY KEY, tags TEXT[] NOT NULL, sizes INT[], seats INT4RANGE NOT NULL,
			length INTERVAL, host INET NOT NULL, net CIDR)`)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS pg_bookings") })

	models, err := gen.FromDB(ctx, db, "pg_bookings")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for f := range reflect.TypeFor[pgBooking]().Fields() {
		want = append(want, f.Name+" "+f.Type.String())
	}
	var got []string
	for _, f := range models[0].Fields {
		got = append(got, f.GoName+" "+f.GoType)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("generated fields %q, want %q", got, want)
	}

	booking := func(id int64) pgBooking {
		return pgBooking{ID: id, Tags: `{a,"b c"}`, Sizes: new("{1,2}"), Seats: "[1,10)", Length: new("1 day 02:00:00"), Host: "10.0.0.1", Net: new("10.0.0.0/8")}
	}
	nulls := pgBooking{ID: 2, Tags: "{}", Seats: "empty", Host: "::1"}
	first := booking(1)
	repo := orm.NewRepo[pgBooking](db)
	if err := repo.Create(ctx, &first); err != nil {
		t.Fatal(err)
	}
	if err := query.NewRepo[pgBooking](db).InsertMany(ctx, []pgBooking{nulls, booking(3)}); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}

	read := func(path string, sess liteorm.Session) {
		t.Helper()
		rows, err := query.Select[pgBooking](sess).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return
		}
		if want := []pgBooking{booking(1), nulls, booking(3)}; !reflect.DeepEqual(rows, want) {
			t.Errorf("%s: rows = %+v, want %+v", path, rows, want)
		}
	}
	read("the pool", db)
	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { read("a transaction", tx); return nil }); err != nil {
		t.Error(err)
	}
	if err := db.RunPinned(ctx, func(p *liteorm.DB) error { read("a pinned connection", p); return nil }); err != nil {
		t.Error(err)
	}
	var tags, length string
	if err := db.QueryRowContext(ctx, "UPDATE pg_bookings SET tags = $1 WHERE id = 1 RETURNING tags, length", "{z}").Scan(&tags, &length); err != nil || tags != "{z}" || length != "1 day 02:00:00" {
		t.Errorf("QueryRow of a RETURNING = %q, %q, %v", tags, length, err)
	}

	var (
		tagList []string
		sizes   []int64
		lasts   time.Duration
		host    netip.Addr
		network netip.Prefix
	)
	if err := db.QueryRowContext(ctx, "SELECT tags, sizes, length - INTERVAL '1 day', host, net FROM pg_bookings WHERE id = 3").Scan(&tagList, &sizes, &lasts, &host, &network); err != nil {
		t.Fatalf("typed destinations: %v", err)
	}
	if !slices.Equal(tagList, []string{"a", "b c"}) || !slices.Equal(sizes, []int64{1, 2}) || lasts != 2*time.Hour || host.String() != "10.0.0.1" || network.String() != "10.0.0.0/8" {
		t.Errorf("typed destinations = %v, %v, %v, %v, %v", tagList, sizes, lasts, host, network)
	}
}
