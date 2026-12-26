package conformance_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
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

type nzTeam struct {
	ID   string `orm:"id,pk"`
	Name string
}

func (nzTeam) TableName() string { return "nz_teams" }

type nzPlayer struct {
	ID     int64
	TeamID string
	Team   *nzTeam `orm:"fk:team_id"`
	DeskID int64
	Desk   *nzDesk
}

func (nzPlayer) TableName() string { return "nz_players" }

type nzDesk struct {
	ID    int64     `orm:"id,pk,noauto"`
	Chair []nzChair `orm:"fk:desk_id"`
}

func (nzDesk) TableName() string { return "nz_desks" }

type nzChair struct {
	ID     int64
	DeskID int64
}

func (nzChair) TableName() string { return "nz_chairs" }

// TestNullAsZeroKey: a foreign key whose NULL was read as zero loads nothing. The zero
// is not sent, which a column of UUIDs would refuse, and it finds no row whose key is
// zero. The zero key of a primary key is a key.
func TestNullAsZeroKey(t *testing.T) {
	const team = "6f1d4b0e-8a57-4c52-9d0c-0d5f6a7b8c9d"
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"nz_chairs", "nz_players", "nz_desks", "nz_teams"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithNullAsZero(true))
			if err := orm.AutoMigrateAll(ctx, db, []any{nzTeam{}, nzDesk{}, nzPlayer{}, nzChair{}}); err != nil {
				t.Fatal(err)
			}
			if b.id == "postgres" {
				for _, q := range []string{
					"ALTER TABLE nz_teams ALTER COLUMN id TYPE uuid USING id::uuid",
					"ALTER TABLE nz_players ALTER COLUMN team_id TYPE uuid USING team_id::uuid",
				} {
					if _, err := db.ExecContext(ctx, q); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, q := range []string{
				"INSERT INTO nz_teams (id, name) VALUES ('" + team + "', 'a')",
				"INSERT INTO nz_desks (id) VALUES (0)",
				"INSERT INTO nz_players (team_id, desk_id) VALUES ('" + team + "', NULL)",
				"INSERT INTO nz_players (team_id, desk_id) VALUES (NULL, NULL)",
				"INSERT INTO nz_chairs (desk_id) VALUES (0)",
			} {
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			players, err := query.Select[nzPlayer](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if err != nil || len(players) != 2 {
				t.Fatalf("%+v, %v", players, err)
			}
			if err := orm.Load[nzPlayer, nzTeam](ctx, db, players, "Team"); err != nil {
				t.Fatal(err)
			}
			if err := orm.LoadPath[nzPlayer](ctx, db, players, "Desk"); err != nil {
				t.Fatal(err)
			}
			if p := players[0]; p.Team == nil || p.Team.Name != "a" || p.Desk != nil {
				t.Errorf("the first player's team %+v, desk %+v", p.Team, p.Desk)
			}
			if p := players[1]; p.Team != nil || p.Desk != nil {
				t.Errorf("the second player's team %+v, desk %+v", p.Team, p.Desk)
			}
			desks := []nzDesk{{}}
			if err := orm.Load[nzDesk, nzChair](ctx, db, desks, "Chair"); err != nil || len(desks[0].Chair) != 1 {
				t.Errorf("the chairs of desk 0: %+v, %v", desks[0].Chair, err)
			}
		})
	}
}

// nzPicky and nzTags scan themselves and refuse a NULL; nzUnknown has a value for it.
type (
	nzPicky   struct{ Text string }
	nzTags    []string
	nzUnknown string
)

func (p *nzPicky) Scan(src any) (err error)      { p.Text, err = nzText(src); return err }
func (p nzPicky) Value() (driver.Value, error)   { return p.Text, nil }
func (v nzTags) Value() (driver.Value, error)    { return strings.Join(v, ","), nil }
func (v nzUnknown) Value() (driver.Value, error) { return string(v), nil }
func (v *nzUnknown) Scan(src any) error {
	if src == nil {
		*v = "unknown"
		return nil
	}
	s, err := nzText(src)
	*v = nzUnknown(s)
	return err
}

func (v *nzTags) Scan(src any) error {
	s, err := nzText(src)
	if err == nil {
		*v = strings.Split(s, ",")
	}
	return err
}

func nzText(src any) (string, error) {
	switch s := src.(type) {
	case string:
		return s, nil
	case []byte:
		return string(s), nil
	}
	return "", fmt.Errorf("can't read a %T", src)
}

type nzSelfRow struct {
	ID    int64
	Picky nzPicky   `orm:"picky,type:text"`
	Tags  nzTags    `orm:"tags,type:text"`
	Mood  nzUnknown `orm:"mood,type:text"`
}

func (nzSelfRow) TableName() string { return "nz_self_rows" }

// TestNullAsZeroScanner: with the option a NULL in the column of a type whose Scan
// refuses it is the zero value; one whose Scan takes it decides. Without the option
// the error of Scan fails the read.
func TestNullAsZeroScanner(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "nz_self_rows")
			t.Cleanup(func() { dropTables(t, b.db, "nz_self_rows") })
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithNullAsZero(true))
			if err := orm.AutoMigrate[nzSelfRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			set := nzSelfRow{Picky: nzPicky{"a"}, Tags: nzTags{"b", "c"}, Mood: "fine"}
			if err := orm.NewRepo[nzSelfRow](db).Create(ctx, &set); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO nz_self_rows (picky) VALUES (NULL)"); err != nil {
				t.Fatal(err)
			}
			got, err := query.Select[nzSelfRow](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if want := []nzSelfRow{set, {ID: 2, Mood: "unknown"}}; err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("All: %+v, %v; want %+v", got, err, want)
			}
			if _, err := query.Select[nzSelfRow](b.db).All(ctx); err == nil || !strings.Contains(err.Error(), "can't read a <nil>") {
				t.Errorf("without the option: %v", err)
			}
		})
	}
}
