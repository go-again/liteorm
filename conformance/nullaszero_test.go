package conformance_test

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type nzLevel int16

type nzLabel string

type nzSpec struct{ A int }

// nzRow has a field of each kind that can't hold a NULL, then some that can.
type nzRow struct {
	ID     int64
	OwnID  int64 `orm:"own_id"` // the row's NzOwner
	Name   string
	Label  nzLabel
	Bytes  string `orm:"bytes,type:bytes"`
	Count  int
	Small  uint8
	Level  nzLevel
	Ratio  float64
	Single float32
	On     bool
	At     time.Time
	Local  time.Time `orm:"local,tz:America/Chicago"`
	Spec   nzSpec    `orm:"spec,codec:json"`

	Ptr  *string
	Null sql.NullInt64
	Raw  []byte
	List *nzSpec `orm:"list,codec:json"`
}

func (nzRow) TableName() string { return "nz_rows" }

type nzOwner struct {
	ID    int64
	Label string
	Rows  []nzRow `orm:"fk:own_id"`
	Both  []nzRow `orm:"m2m:nz_links,joinfk:owner_id,joinref:row_id"`
}

func (nzOwner) TableName() string { return "nz_owners" }

// TestNullAsZero: with the option a NULL reads as the zero value of every field that
// can't hold one, in each read of whole rows; without it the read fails. A value
// reads the same either way.
func TestNullAsZero(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	full := nzRow{
		OwnID: 1, Name: "n", Label: "l", Bytes: "b", Count: 1, Small: 2, Level: 3, Ratio: 1.5, Single: 2.5, On: true,
		At: at, Local: at, Spec: nzSpec{A: 1}, Ptr: new("p"), Null: sql.NullInt64{Int64: 4, Valid: true}, Raw: []byte("r"), List: &nzSpec{A: 2},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"nz_links", "nz_rows", "nz_owners"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			strict := b.db
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithNullAsZero(true), liteorm.WithStrictScan(true))
			if err := orm.AutoMigrateAll(ctx, db, []any{nzOwner{}, nzRow{}}); err != nil {
				t.Fatal(err)
			}
			rows := orm.NewRepo[nzRow](db)
			if err := orm.NewRepo[nzOwner](db).Create(ctx, &nzOwner{Label: "o"}); err != nil {
				t.Fatal(err)
			}
			want := full
			if b.id == "mssql" { // a string can't be written to a binary column there
				want.Bytes = ""
				if err := rows.Omit("bytes").Create(ctx, &want); err != nil {
					t.Fatal(err)
				}
			} else if err := rows.Create(ctx, &want); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				"INSERT INTO nz_rows (own_id) VALUES (1)",
				"INSERT INTO nz_links (owner_id, row_id) VALUES (1, 1)",
				"INSERT INTO nz_links (owner_id, row_id) VALUES (1, 2)",
			} {
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			bare := nzRow{ID: 2, OwnID: 1}

			same := func(name string, got []nzRow, err error) {
				t.Helper()
				if err != nil || len(got) != 2 {
					t.Errorf("%s: %d rows, %v", name, len(got), err)
					return
				}
				if got[0].ID == 2 { // an unordered read
					got[0], got[1] = got[1], got[0]
				}
				g := got[0]
				if !g.At.Equal(want.At) || !g.Local.Equal(want.Local) {
					t.Errorf("%s: times %v, %v", name, g.At, g.Local)
				}
				g.At, g.Local = want.At, want.Local
				if !reflect.DeepEqual(g, want) {
					t.Errorf("%s:\n got %+v\nwant %+v", name, g, want)
				}
				if !reflect.DeepEqual(got[1], bare) {
					t.Errorf("%s:\n got %+v\nwant %+v", name, got[1], bare)
				}
			}
			byID := query.Asc(query.Col[int64]("id"))
			got, err := query.Select[nzRow](db).OrderBy(byID).All(ctx)
			same("All", got, err)
			got, err = rows.OrderBy(byID).Find(ctx)
			same("Find", got, err)
			got, err = query.Raw[nzRow](ctx, db, "SELECT * FROM nz_rows ORDER BY id")
			same("Raw", got, err)
			got = nil
			for v, err := range query.Select[nzRow](db).OrderBy(byID).Iter(ctx) {
				if err != nil {
					t.Errorf("Iter: %v", err)
				}
				got = append(got, v)
			}
			same("Iter", got, nil)
			err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) (err error) {
				got, err = query.Select[nzRow](tx).OrderBy(byID).All(ctx)
				return err
			})
			same("in a transaction", got, err)
			for _, field := range []string{"Rows", "Both"} {
				owners := []nzOwner{{ID: 1}}
				err := orm.Load[nzOwner, nzRow](ctx, db, owners, field)
				same("Load "+field, append(owners[0].Rows, owners[0].Both...), err)
				owners = []nzOwner{{ID: 1}}
				err = orm.LoadPath[nzOwner](ctx, db, owners, field)
				same("LoadPath "+field, append(owners[0].Rows, owners[0].Both...), err)
			}
			type part struct {
				Name  string
				Total int
			}
			parts, err := query.Into[nzRow, part](ctx, query.Select[nzRow](db).OrderBy(byID), query.Name("name"), query.RawExpr("count AS total"))
			if err != nil || !reflect.DeepEqual(parts, []part{{"n", 1}, {}}) {
				t.Errorf("Into: %+v, %v", parts, err)
			}
			all := query.Update[nzRow](db).Set(query.Col[int64]("own_id").To(1)).Where("1 = 1")
			if feat := db.Dialect().Features(); feat.Has(dialect.FeatReturning) || feat.Has(dialect.FeatOutput) {
				got, err = all.Returning(ctx)
				same("Returning", got, err)
			}
			if db.Dialect().Features().Has(dialect.FeatReturningOld) {
				changes, err := all.ReturningChanges(ctx)
				var before, after []nzRow
				for _, c := range changes {
					before, after = append(before, c.Before), append(after, c.After)
				}
				same("ReturningChanges, before", before, err)
				same("ReturningChanges, after", after, err)
			}

			// Off, the same row is an error, and a single column is one either way.
			if _, err := query.Select[nzRow](strict).All(ctx); err == nil || !strings.Contains(err.Error(), "NULL") {
				t.Errorf("without the option: %v", err)
			}
			if _, err := query.Pluck(ctx, query.Select[nzRow](db), query.Col[string]("name")); err == nil {
				t.Error("Pluck read a NULL into a string")
			}

			// A full update writes the zero values back.
			v, err := rows.Get(ctx, 2)
			if err != nil {
				t.Fatal(err)
			}
			if b.id == "mssql" {
				return
			}
			if err := rows.Update(ctx, &v); err != nil {
				t.Fatal(err)
			}
			if v, err := query.Select[nzRow](strict).Filter(query.Col[int64]("id").Eq(2)).First(ctx); err != nil || v.Name != "" || !v.At.IsZero() {
				t.Errorf("after an update: %+v, %v", v, err)
			}
		})
	}
}
