package mssql_test

import (
	"context"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// localSlot has a zone-less column of every kind, two of them declared by their
// type, and a datetimeoffset one declared too.
type localSlot struct {
	ID    int64     `orm:"id,pk,noauto"`
	Slot  time.Time `orm:"slot"`
	Day   time.Time `orm:"day,type:date"`
	Clock time.Time `orm:"clock,type:time"`
	Sent  time.Time `orm:"sent,type:datetimeoffset"`
}

func (localSlot) TableName() string { return "local_slots" }

// openSlots opens the live database with rows columns in New York time and a
// local_slots table holding the slots 1 to 3, an hour apart from at.
func openSlots(t *testing.T, at time.Time) *liteorm.DB {
	t.Helper()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	db, err := mssql.Open(ctx, liveDSN(t), mssql.WithLocation(ny))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS local_slots")
		_ = db.Close()
	})
	for _, stmt := range []string{
		"DROP TABLE IF EXISTS local_slots",
		"CREATE TABLE local_slots (id bigint NOT NULL, slot datetime2 PRIMARY KEY, day date NOT NULL, clock time NOT NULL, sent datetimeoffset NOT NULL)",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		s := slotAt(int64(i+1), at.Add(time.Duration(i)*time.Hour))
		if err := orm.NewRepo[localSlot](db).Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func slotAt(id int64, t time.Time) *localSlot {
	return &localSlot{ID: id, Slot: t, Day: t, Clock: t, Sent: t}
}

// TestWithLocationBuilderPaths_Live: with a location, a time finds the rows that
// hold its instant wherever a builder binds one, whatever the text around it reads
// like, and is stored as that instant by every write.
func TestWithLocationBuilderPaths_Live(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 23, 1, 30, 0, 0, time.UTC) // 20:30 on the 22nd in New York
	db := openSlots(t, at)
	two := at.Add(time.Hour)
	slot, sent, id := query.Col[time.Time]("slot"), query.Col[time.Time]("sent"), query.Col[int64]("id")
	sel := func() *query.SelectBuilder[localSlot] { return query.Select[localSlot](db) }
	sub := func() *query.SelectBuilder[localSlot] { return sel().Project("id").Filter(slot.Eq(two)) }

	for name, b := range map[string]*query.SelectBuilder[localSlot]{
		"Filter":               sel().Filter(slot.Eq(two)),
		"In":                   sel().Filter(slot.In(two)),
		"Where":                sel().Where("slot = ?", two),
		"Where on a CASE":      sel().Where("CASE WHEN id > 0 THEN slot END = ?", two),
		"JoinSub":              sel().JoinSub(query.InnerJoin, "j", sub(), "j.id = local_slots.id AND local_slots.slot = ?", two),
		"Join of VALUES":       sel().Join("JOIN (VALUES (?)) AS v(at) ON v.at = local_slots.slot", two),
		"InQuery":              sel().Filter(id.InQuery(sub())),
		"Exists":               sel().Filter(slot.Eq(two), query.Exists(sub())),
		"FromSubquery":         query.FromSubquery[localSlot](db, "d", sel().Filter(slot.Eq(two))),
		"declared offset":      sel().Filter(sent.Eq(two)),
		"declared offset In":   sel().Filter(sent.In(two, two)),
		"declared offset raw":  sel().Where("sent = ?", mssqldriver.DateTimeOffset(two)),
		"declared date, time":  sel().Filter(query.Col[time.Time]("day").Eq(two), query.Col[time.Time]("clock").Eq(two)),
		"time of a wall clock": sel().Filter(query.Col[time.Time]("clock").Ge(two)).Filter(slot.Le(two)),
	} {
		rows, err := b.All(ctx)
		if err != nil || len(rows) != 1 || rows[0].ID != 2 {
			t.Errorf("%s reads %+v, %v; want slot 2", name, rows, err)
		} else if r := rows[0]; !r.Slot.Equal(two) || !r.Sent.Equal(two) || r.Day.Format(time.DateOnly) != "2026-12-22" || r.Clock.Format("15:04") != "21:30" {
			t.Errorf("%s reads %+v, want %v in every column", name, r, two)
		}
	}
	if ids, err := query.Pluck(ctx, sel().Project("id").GroupBy(query.Name("id")).Having("MAX(slot) = ?", two), id); err != nil || len(ids) != 1 {
		t.Errorf("Having finds %v, %v; want slot 2", ids, err)
	}
	if d, err := query.PluckExprFirst[localSlot, int64](ctx, sel().Filter(slot.Eq(two)), "DATEDIFF(minute, slot, ?)", two); err != nil || d != 0 {
		t.Errorf("an argument of the select list is %d minutes off, %v", d, err)
	}

	// A keyset walk by the time itself visits each row once.
	var walked []int64
	err := orm.NewRepo[localSlot](db).Where("slot >= ?", two).FindInBatches(ctx, 1, func(b []localSlot) error {
		walked = append(walked, b[0].ID)
		return nil
	})
	if err != nil || len(walked) != 2 {
		t.Errorf("FindInBatches visits %v, %v; want slots 2 and 3", walked, err)
	}

	// The conflict target of an upsert is a zone-less time: the row meets itself.
	moved := slotAt(20, two)
	if err := query.NewRepo[localSlot](db).Upsert(ctx, moved, query.OnConflict("slot")); err != nil {
		t.Errorf("Upsert by a time: %v", err)
	}
	if n, err := sel().Count(ctx); err != nil || n != 3 {
		t.Errorf("%d rows after the upsert, %v; want 3", n, err)
	}

	// Every write keeps the instant, a declared datetimeoffset's included.
	three := at.Add(2 * time.Hour)
	for name, c := range map[string]struct {
		set  query.Assignment
		want time.Time
	}{
		"To":                   {sent.To(three), three},
		"ToExpr":               {sent.ToExpr("?", three), three},
		"ToExpr of a subquery": {sent.ToExpr("COALESCE((SELECT MAX(sent) FROM local_slots WHERE 1 = 0), ?)", at), at},
	} {
		if n, err := query.Update[localSlot](db).Set(c.set).Filter(slot.Eq(three)).Exec(ctx); err != nil || n != 1 {
			t.Errorf("%s updates %d rows, %v; want 1", name, n, err)
		}
		if n, err := sel().Filter(sent.Eq(c.want), slot.Eq(three)).Count(ctx); err != nil || n != 1 {
			t.Errorf("%s stores another instant than %v (%d rows, %v)", name, c.want, n, err)
		}
	}
	// An expression that compares takes a type that says so. The key takes Unvalidated to be assigned.
	flagged := id.Unvalidated().ToExpr("CASE WHEN slot = ? THEN 99 ELSE 0 END", mssqldriver.DateTime1(three))
	if _, err := query.Update[localSlot](db).Set(flagged).Filter(slot.Eq(three)).Exec(ctx); err != nil {
		t.Error(err)
	}
	if n, err := sel().Filter(id.Eq(99)).Count(ctx); err != nil || n != 1 {
		t.Errorf("a DateTime1 compared in ToExpr matches %d rows, %v; want 1", n, err)
	}

	// An optimistic lock on the time read, and a delete by it.
	rows, err := sel().Filter(slot.Eq(three)).All(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read %+v, %v", rows, err)
	}
	if n, err := query.Update[localSlot](db).Set(slot.To(three.Add(time.Hour))).Filter(slot.Eq(rows[0].Slot)).Exec(ctx); err != nil || n != 1 {
		t.Errorf("optimistic lock updates %d rows, %v; want 1", n, err)
	}
	if n, err := query.Delete[localSlot](db).Filter(slot.Eq(three.Add(time.Hour))).Exec(ctx); err != nil || n != 1 {
		t.Errorf("delete by a time removes %d rows, %v; want 1", n, err)
	}
	if n, err := sel().Count(ctx); err != nil || n != 2 {
		t.Errorf("%d rows left, %v; want 2", n, err)
	}
}

type localVisit struct {
	ID   int64      `orm:"id,pk,noauto"`
	At   time.Time  `orm:"at"`
	Gone *time.Time `orm:"gone,soft_delete"`
}

func (localVisit) TableName() string { return "local_visits" }

// TestWithLocationSoftDelete_Live: a soft delete stamps the instant, and OnlyDeleted
// reads it back.
func TestWithLocationSoftDelete_Live(t *testing.T) {
	ctx := context.Background()
	db, err := mssql.Open(ctx, liveDSN(t), mssql.WithLocation(time.FixedZone("tokyo", 9*3600)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS local_visits")
		_ = db.Close()
	})
	for _, stmt := range []string{"DROP TABLE IF EXISTS local_visits", "CREATE TABLE local_visits (id bigint PRIMARY KEY, at datetime2 NOT NULL, gone datetime2 NULL)"} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	repo := orm.NewRepo[localVisit](db)
	v := &localVisit{ID: 1, At: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}
	before := time.Now().Add(-time.Minute)
	if err := repo.Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, v); err != nil {
		t.Fatal(err)
	}
	gone, err := repo.OnlyDeleted().Where("gone > ? AND gone < ?", before, time.Now().Add(time.Minute)).Find(ctx)
	if err != nil || len(gone) != 1 || gone[0].Gone == nil || gone[0].Gone.Before(before) {
		t.Errorf("deleted rows of the last minute = %+v, %v; want one", gone, err)
	}
}
