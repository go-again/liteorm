package conformance_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type asDoc struct {
	ID    int64             `orm:"id,pk"`
	Name  string            `orm:"name"`
	Nick  *string           `orm:"nick"`
	On    bool              `orm:"is_on"`
	N     int64             `orm:"n"`
	Tags  []string          `orm:"tags,codec:json"`
	Meta  map[string]string `orm:"meta,codec:gob"`
	Login time.Time         `orm:"login,codec:unixtime"`
}

func (asDoc) TableName() string { return "as_docs" }

// asStored reads the columns of as_docs as they are stored.
type asStored struct {
	Tags  string `db:"tags"`
	Meta  []byte `db:"meta"`
	Login int64  `db:"login"`
}

// TestAssignmentsStoreAsInsertDoes: To on a field with a codec stores exactly
// what an insert of the same value does, and a typed filter on such a column
// finds the row, on every backend.
func TestAssignmentsStoreAsInsertDoes(t *testing.T) {
	ctx := context.Background()
	login := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	tags, meta := []string{"a", "b"}, map[string]string{"k": "v"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS as_docs")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS as_docs") })
			if err := orm.AutoMigrate[asDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[asDoc](b.db)
			nick := "n"
			inserted := &asDoc{Name: "inserted", Nick: &nick, Tags: tags, Meta: meta, Login: login}
			updated := &asDoc{Name: "updated", Nick: &nick, Login: login.Add(-time.Hour)}
			for _, d := range []*asDoc{inserted, updated} {
				if err := repo.Insert(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			id := query.Col[int64]("id")
			n, err := query.Update[asDoc](b.db).
				Set(query.Col[[]string]("tags").To(tags), query.Col[map[string]string]("meta").To(meta), query.Col[time.Time]("login").To(login)).
				Set(query.Col[bool]("is_on").To(true), query.Col[string]("nick").ToNull(), query.Col[int64]("n").Inc(5), query.Col[string]("name").ToExpr("UPPER(name)")).
				Filter(id.Eq(updated.ID)).Exec(ctx)
			if err != nil || n != 1 {
				t.Fatalf("UPDATE = %d, %v", n, err)
			}
			var stored []asStored
			for _, d := range []*asDoc{inserted, updated} {
				rows, err := query.Into[asDoc, asStored](ctx, query.Select[asDoc](b.db).Filter(id.Eq(d.ID)), query.Name("tags"), query.Name("meta"), query.Name("login"))
				if err != nil || len(rows) != 1 {
					t.Fatalf("stored form: %d rows, %v", len(rows), err)
				}
				stored = append(stored, rows[0])
			}
			if !reflect.DeepEqual(stored[0], stored[1]) {
				t.Errorf("the update stored %+v, the insert %+v", stored[1], stored[0])
			}
			got, err := repo.Get(ctx, updated.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Tags, tags) || !reflect.DeepEqual(got.Meta, meta) || !got.Login.Equal(login) || !got.On || got.Nick != nil || got.N != 5 || got.Name != "UPDATED" {
				t.Errorf("read back %+v", got)
			}

			if _, err := query.Update[asDoc](b.db).Set(query.Col[int64]("n").Dec(2)).Filter(id.Eq(updated.ID)).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			for name, c := range map[string]struct {
				p    query.Predicate
				want int64
			}{
				"Eq on json":        {query.Col[[]string]("tags").Eq(tags), 2},
				"Eq on json, other": {query.Col[[]string]("tags").Eq([]string{"a"}), 0},
				"Contains on json":  {query.Col[[]string]("tags").Contains(`"b"`), 2},
				"Eq on unixtime":    {query.Col[time.Time]("login").Eq(login), 2},
				"Gt on unixtime":    {query.Col[time.Time]("login").Gt(login.Add(-time.Second)), 2},
				"Lt on unixtime":    {query.Col[time.Time]("login").Lt(login), 0},
				"Dec":               {query.Col[int64]("n").Eq(3), 1},
			} {
				if n, err := query.Select[asDoc](b.db).Filter(c.p).Count(ctx); err != nil || n != c.want {
					t.Errorf("%s matches %d rows, %v; want %d", name, n, err, c.want)
				}
			}
		})
	}
}

// TestAssignmentMismatchLeavesTransactionUsable: a value of the wrong kind is
// refused before anything reaches the server, so the transaction it was in goes
// on.
func TestAssignmentMismatchLeavesTransactionUsable(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS as_docs")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS as_docs") })
			if err := orm.AutoMigrate[asDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			doc := &asDoc{Name: "x"}
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				if err := query.NewRepo[asDoc](tx).Insert(ctx, doc); err != nil {
					return err
				}
				byID := query.Col[int64]("id").Eq(doc.ID)
				for _, a := range []query.Assignment{query.Col[int]("is_on").To(5), query.Col[string]("is_on").To("maybe"), query.Col[string]("name").ToNull()} {
					if _, err := query.Update[asDoc](tx).Set(a).Filter(byID).Exec(ctx); err == nil || !strings.HasPrefix(err.Error(), "query: column") {
						t.Errorf("err = %v, want a build error", err)
					}
				}
				if _, err := query.Select[asDoc](tx).Filter(query.Col[string]("is_on").Eq("maybe")).All(ctx); err == nil || !strings.HasPrefix(err.Error(), "query: column") {
					t.Errorf("filter: err = %v, want a build error", err)
				}
				_, err := query.Update[asDoc](tx).Set(query.Col[bool]("is_on").To(true)).Filter(byID).Exec(ctx)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := query.NewRepo[asDoc](b.db).Get(ctx, doc.ID); err != nil || !got.On {
				t.Errorf("after the transaction: %+v, %v", got, err)
			}
		})
	}
}

type asStamp struct {
	ID   int64     `orm:"id,pk,noauto"`
	Body string    `orm:"body,type:varchar(40)"`
	Upd  time.Time `orm:"upd,type:datetime"`
}

func (asStamp) TableName() string { return "as_stamps" }

// TestMSSQLOptimisticLockOnDatetime: an update guarded by the DATETIME value
// last read applies once, and the value it sets matches the next one. The rows
// it returns read as a SELECT reads them, in a column of another code page too.
func TestMSSQLOptimisticLockOnDatetime(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS as_stamps",
		"CREATE TABLE as_stamps (id BIGINT PRIMARY KEY, body VARCHAR(40) COLLATE Cyrillic_General_CI_AS NOT NULL, upd DATETIME NOT NULL)",
		"INSERT INTO as_stamps VALUES (1, 'x', '2026-12-22T10:00:00.127')")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS as_stamps") })
	repo := query.NewRepo[asStamp](db)
	first, err := repo.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	id, upd := query.Col[int64]("id"), query.Col[time.Time]("upd")
	now := time.Date(2026, 12, 23, 1, 2, 3, 456789123, time.UTC)
	guarded := func(seen, now time.Time) []asStamp {
		t.Helper()
		got, err := query.Update[asStamp](db).Set(upd.To(now), query.Col[string]("body").To("Привет")).Filter(id.Eq(1), upd.Eq(seen)).Returning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := guarded(first.Upd, now)
	if len(got) != 1 {
		t.Fatalf("the update guarded by the value read matched %d rows, want 1", len(got))
	}
	if want, err := repo.Get(ctx, 1); err != nil || got[0] != want || want.Body != "Привет" {
		t.Errorf("Returning = %+v, a SELECT %+v, %v", got[0], want, err)
	}
	if again := guarded(first.Upd, now.Add(time.Hour)); len(again) != 0 {
		t.Error("an update guarded by a value since replaced matched")
	}
	if n, err := query.Select[asStamp](db).Filter(upd.Eq(now)).Count(ctx); err != nil || n != 1 {
		t.Errorf("the value set matches %d rows, %v; want 1", n, err)
	}
}
