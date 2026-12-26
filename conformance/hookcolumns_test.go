package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

// hcChange is what the hooks of the models below do with their event's columns.
type hcChange string

func (c hcChange) apply(cols *[]string) {
	switch c {
	case "sort":
		slices.Sort(*cols)
	case "reverse":
		slices.Reverse(*cols)
	case "overwrite":
		for i := range *cols {
			(*cols)[i] = "note"
		}
	case "cut":
		*cols = (*cols)[:1]
	case "clear":
		*cols = nil
	case "append":
		*cols = append(*cols, "nonsense")
	}
}

type hcDoc struct {
	ID     int64
	Slug   string   `orm:"slug,size:40,unique"`
	Note   string   `orm:"note,size:40"`
	Body   string   `orm:"body,size:40"`
	Change hcChange `orm:"-"`
}

func (hcDoc) TableName() string { return "hc_docs" }

func (d *hcDoc) BeforeSave(_ context.Context, ev *orm.Event[hcDoc]) error {
	d.Change.apply(&ev.Columns)
	return nil
}

func (d *hcDoc) AfterCreate(_ context.Context, ev *orm.Event[hcDoc]) error {
	d.Change.apply(&ev.Columns)
	return nil
}

// hcBase's hook is one of an embedded struct.
type hcBase struct {
	Slug   string   `orm:"slug,size:40,unique"`
	Note   string   `orm:"note,size:40"`
	Body   string   `orm:"body,size:40"`
	Change hcChange `orm:"-"`
}

func (d *hcBase) BeforeSave(_ context.Context, ev *orm.Event[hcBase]) error {
	d.Change.apply(&ev.Columns)
	return nil
}

func (d *hcBase) AfterSave(_ context.Context, ev *orm.Event[hcBase]) error {
	d.Change.apply(&ev.Columns)
	return nil
}

type hcPart struct {
	ID int64
	hcBase
}

func (hcPart) TableName() string { return "hc_parts" }

// TestHookChangesColumns: the columns of a hook's event are the hook's to change: each
// write stores the columns it was asked for, each value in its own.
func TestHookChangesColumns(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "hc_docs", "hc_parts")
			t.Cleanup(func() { dropTables(t, b.db, "hc_docs", "hc_parts") })
			t.Run("own", func(t *testing.T) {
				testHookChangesColumns(t, b,
					func(id int64, f [3]string, c hcChange) *hcDoc { return &hcDoc{id, f[0], f[1], f[2], c} },
					func(d hcDoc) [3]string { return [3]string{d.Slug, d.Note, d.Body} })
			})
			t.Run("embedded", func(t *testing.T) {
				testHookChangesColumns(t, b,
					func(id int64, f [3]string, c hcChange) *hcPart { return &hcPart{id, hcBase{f[0], f[1], f[2], c}} },
					func(d hcPart) [3]string { return [3]string{d.Slug, d.Note, d.Body} })
			})
		})
	}
}

func testHookChangesColumns[T any](t *testing.T, b liveDB, model func(id int64, fields [3]string, c hcChange) *T, fields func(T) [3]string) {
	ctx := context.Background()
	type repo = *orm.Repo[T]
	r := orm.NewRepo[T](b.db)
	if err := orm.AutoMigrate[T](ctx, b.db); err != nil {
		t.Fatal(err)
	}
	a, x, y := [3]string{"a", "note a", "body a"}, [3]string{"x", "note x", "body x"}, [3]string{"y", "note y", "body y"}
	a2 := [3]string{"a", "note 2", "body 2"}
	onSlug := query.OnConflict("slug")
	for _, c := range []hcChange{"sort", "reverse", "overwrite", "cut", "clear", "append"} {
		for name, tc := range map[string]struct {
			write func(r repo, id int64) error // of the row a, whose key is id
			want  [][3]string
		}{
			"Create": {func(r repo, _ int64) error { return r.Create(ctx, model(0, x, c)) }, [][3]string{a, x}},
			// The hook of the second row runs once the first one's values are taken.
			"CreateInBatches": {func(r repo, _ int64) error {
				return r.CreateInBatches(ctx, []*T{model(0, x, ""), model(0, y, c)}, 0)
			}, [][3]string{a, x, y}},
			"CreateWithRelations": {func(r repo, _ int64) error { return r.CreateWithRelations(ctx, model(0, x, c)) }, [][3]string{a, x}},
			"Update":              {func(r repo, id int64) error { return r.Update(ctx, model(id, a2, c)) }, [][3]string{a2}},
			"Updates":             {func(r repo, id int64) error { return r.Updates(ctx, model(id, a2, c), "slug", "note") }, [][3]string{{"a", "note 2", "body a"}}},
			"Save":                {func(r repo, id int64) error { return r.Save(ctx, model(id, a2, c)) }, [][3]string{a2}},
			"Upsert":              {func(r repo, _ int64) error { return r.Upsert(ctx, model(0, a2, c), onSlug) }, [][3]string{a2}},
			"UpsertInBatches": {func(r repo, _ int64) error {
				return r.UpsertInBatches(ctx, []*T{model(0, x, ""), model(0, a2, c), model(0, y, c)}, onSlug, 0)
			}, [][3]string{a2, x, y}},
		} {
			t.Run(string(c)+"/"+name, func(t *testing.T) {
				if _, err := r.Filter(query.Col[int64]("id").Gt(0)).DeleteMatching(ctx); err != nil {
					t.Fatal(err)
				}
				if err := r.Create(ctx, model(0, a, "")); err != nil {
					t.Fatal(err)
				}
				id, err := query.Max(ctx, query.Select[T](b.db), query.Col[int64]("id"))
				if err != nil {
					t.Fatal(err)
				}
				if err := tc.write(r, id); err != nil {
					t.Fatal(err)
				}
				rows, err := r.OrderBy(query.Asc(query.Col[string]("slug"))).Find(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var got [][3]string
				for _, row := range rows {
					got = append(got, fields(row))
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("the table holds %q, want %q", got, tc.want)
				}
			})
		}
	}
}
