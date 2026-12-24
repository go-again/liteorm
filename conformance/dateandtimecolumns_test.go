package conformance_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/golang-sql/civil"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type openingHour struct {
	ID    int64        `orm:"id,pk,noauto"`
	Day   time.Time    `orm:"day,type:date"`
	Opens time.Time    `orm:"opens,type:time"`
	Short time.Time    `orm:"short,type:time(3)"`
	Until sql.NullTime `orm:"until,type:time"`
	Last  *time.Time   `orm:"last,type:date"`
}

func (openingHour) TableName() string { return "opening_hours" }

// TestMSSQLDateAndTimeColumns: a time.Time is written to a DATE and a TIME column
// as its date and its time of day in UTC, and filters them by the same, whichever
// way the value gets there.
func TestMSSQLDateAndTimeColumns(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS opening_hours")
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE IF EXISTS opening_hours") })
	if err := orm.AutoMigrate[openingHour](ctx, db); err != nil {
		t.Fatal(err)
	}
	// 150 ns is between two steps of TIME(7): the driver cuts it, on every path.
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 30, 0, 123_456_150, time.UTC) }
	hour := func(id int64, day, h int) *openingHour {
		last := at(day, h)
		return &openingHour{ID: id, Day: at(day, h), Opens: at(day, h), Short: at(day, h), Until: sql.NullTime{Time: at(day, h+1), Valid: true}, Last: &last}
	}
	repo, q := orm.NewRepo[openingHour](db), query.NewRepo[openingHour](db)
	if err := repo.Create(ctx, hour(1, 21, 8)); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertMany(ctx, []openingHour{*hour(2, 22, 9), {ID: 3, Day: at(23, 0), Opens: at(23, 10), Short: at(23, 10)}}); err != nil {
		t.Fatal(err)
	}
	if err := q.Upsert(ctx, hour(2, 22, 9), query.OnConflict("id")); err != nil {
		t.Fatal(err)
	}

	rows, err := query.Select[openingHour](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("read %d rows, %v; want 3", len(rows), err)
	}
	two := rows[1]
	if got := two.Day.Format(time.RFC3339Nano); got != "2026-12-22T00:00:00Z" {
		t.Errorf("a date reads as %s", got)
	}
	if got := two.Opens.Format("15:04:05.999999999"); got != "09:30:00.1234561" {
		t.Errorf("a time reads as %s", got)
	}
	if rows[2].Until.Valid || rows[2].Last != nil {
		t.Errorf("NULLs read as %+v", rows[2])
	}

	id, day, opens, short := query.Col[int64]("id"), query.Col[time.Time]("day"), query.Col[time.Time]("opens"), query.Col[time.Time]("short")
	plus2 := time.FixedZone("plus2", 7200)
	for name, c := range map[string]struct {
		p    query.Predicate
		want []int64
	}{
		"time Eq the value written":  {opens.Eq(at(22, 9)), []int64{2}},
		"time Eq in another zone":    {opens.Eq(at(22, 9).In(plus2)), []int64{2}},
		"time Eq the value read":     {opens.Eq(two.Opens), []int64{2}},
		"time Ne":                    {opens.Ne(two.Opens), []int64{1, 3}},
		"time Gt":                    {opens.Gt(two.Opens), []int64{3}},
		"time Ge on any date":        {opens.Ge(at(1, 9)), []int64{2, 3}},
		"time Lt":                    {opens.Lt(two.Opens), []int64{1}},
		"time Le":                    {opens.Le(two.Opens), []int64{1, 2}},
		"time In":                    {opens.In(at(1, 8), at(1, 10)), []int64{1, 3}},
		"time(3) Eq the value read":  {short.Eq(two.Short), []int64{2}},
		"NullTime Eq":                {query.Col[sql.NullTime]("until").Eq(two.Until), []int64{2}},
		"date Eq at any time of day": {day.Eq(at(22, 23)), []int64{2}},
		"date Eq the value read":     {day.Eq(two.Day), []int64{2}},
		"date Ge":                    {day.Ge(at(22, 23)), []int64{2, 3}},
		"date Lt":                    {day.Lt(at(22, 23)), []int64{1}},
		"date pointer Eq":            {query.Col[*time.Time]("last").Eq(two.Last), []int64{2}},
		"nested":                     {query.And(day.Eq(at(22, 1)), query.Or(opens.Eq(two.Opens), opens.Eq(at(1, 1)))), []int64{2}},
	} {
		got, err := query.Pluck(ctx, query.Select[openingHour](db).Filter(c.p).OrderBy(query.Asc(id)), id)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s matches %v, %v; want %v", name, got, err, c.want)
		}
	}
	// A raw fragment does not know the column, so it takes the driver's types.
	n, err := query.Select[openingHour](db).Where("opens = ? AND day = ?", civil.TimeOf(two.Opens), civil.DateOf(two.Day)).Count(ctx)
	if err != nil || n != 1 {
		t.Errorf("raw fragment with civil values = %d, %v; want 1", n, err)
	}

	if n, err := query.Update[openingHour](db).Set(opens.To(at(1, 12)), day.To(at(24, 12))).Filter(opens.Eq(two.Opens), day.Eq(two.Day)).Exec(ctx); err != nil || n != 1 {
		t.Errorf("Update = %d, %v; want 1", n, err)
	}
	back, err := query.Update[openingHour](db).Set(opens.To(at(1, 13))).Filter(opens.Eq(at(1, 12))).Returning(ctx)
	if err != nil || len(back) != 1 || back[0].Opens.Format("15:04:05.999999999") != "13:30:00.1234561" || back[0].Day.Format(time.DateOnly) != "2026-12-24" {
		t.Errorf("Returning = %+v, %v", back, err)
	}
	if n, err := query.Delete[openingHour](db).Filter(opens.Lt(at(1, 9))).Exec(ctx); err != nil || n != 1 {
		t.Errorf("Delete = %d, %v; want 1", n, err)
	}
}
