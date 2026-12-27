package conformance_test

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type kcScope map[string]string

// kcGrant has a map for its key, and one part of kcMark's key is a slice.
type kcGrant struct {
	ID     kcScope  `orm:"id,pk,size:120,codec:json"`
	Name   string   `orm:"name,size:40"`
	Uses   []kcUse  `orm:"fk:grant_id"`
	Latest *kcFinal `orm:"fk:grant_id"`
	Tags   []kcTag  `orm:"m2m:kc_grant_tags"`
}

type kcUse struct {
	ID      int64
	GrantID *kcScope `orm:"grant_id,size:120,codec:json"`
	Note    string   `orm:"note,size:40"`
	Grant   *kcGrant `orm:"fk:grant_id"`
}

type kcFinal struct {
	ID      int64
	GrantID *kcScope `orm:"grant_id,size:120,codec:json"`
}

type kcTag struct {
	ID   []byte `orm:"id,pk,size:60,codec:json"`
	Name string `orm:"name,size:40"`
}

type kcMark struct {
	Area string `orm:"area,pk,size:20"`
	Path []int  `orm:"path,pk,size:60,codec:json"`
	Name string `orm:"name,size:40"`
}

func (kcGrant) TableName() string { return "kc_grants" }
func (kcUse) TableName() string   { return "kc_uses" }
func (kcFinal) TableName() string { return "kc_finals" }
func (kcTag) TableName() string   { return "kc_tags" }
func (kcMark) TableName() string  { return "kc_marks" }

// TestKeyCodec: a primary key stored through a deterministic codec finds its row in every
// statement and joins every kind of relation.
func TestKeyCodec(t *testing.T) {
	ctx := context.Background()
	wide := func() kcScope { return kcScope{"z": "1", "a": "<2>", "m": "3", "b": "4", "k": "5"} }
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"kc_grant_tags", "kc_uses", "kc_finals", "kc_grants", "kc_tags", "kc_marks"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{kcGrant{}, kcUse{}, kcFinal{}, kcTag{}, kcMark{}}); err != nil {
				t.Fatal(err)
			}
			check := func(what string, err error) {
				t.Helper()
				if err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			grants, tags := orm.NewRepo[kcGrant](b.db), orm.NewRepo[kcTag](b.db)

			t.Run("rows", func(t *testing.T) {
				check("Create", grants.Create(ctx, &kcGrant{ID: wide(), Name: "wide"}))
				if err := grants.Create(ctx, &kcGrant{ID: wide()}); !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("Create again: %v, want ErrUnique", err)
				}
				// A row another program stored: the keys sorted, < and > escaped.
				stored := `{"a":"\u003c2\u003e","n":"1"}`
				if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
					stored = strings.ReplaceAll(stored, `\`, `\\`)
				}
				if _, err := b.db.Exec(ctx, "INSERT INTO kc_grants (id, name) VALUES ('"+stored+"', 'raw')"); err != nil {
					t.Fatal(err)
				}
				got, err := grants.Get(ctx, kcScope{"n": "1", "a": "<2>"})
				if err != nil || got.Name != "raw" || !maps.Equal(got.ID, kcScope{"n": "1", "a": "<2>"}) {
					t.Errorf("Get of a stored row = %+v, %v", got, err)
				}
				if got, err := grants.Get(ctx, map[string]string(wide())); err != nil || got.Name != "wide" {
					t.Errorf("Get by a plain map = %+v, %v", got, err)
				}
				if _, err := grants.Get(ctx, kcScope{"a": "9"}); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("Get of no row: %v", err)
				}
				rows, err := grants.GetMany(ctx, wide(), kcScope{"n": "1", "a": "<2>"}, kcScope{})
				if err != nil || len(rows) != 2 {
					t.Errorf("GetMany = %+v, %v; want two rows", rows, err)
				}
				seen := 0
				check("FindInBatches", grants.FindInBatches(ctx, 1, func(rows []kcGrant) error { seen += len(rows); return nil }))
				if seen != 2 {
					t.Errorf("FindInBatches passed %d rows, want 2", seen)
				}
				check("Update", grants.Update(ctx, &kcGrant{ID: wide(), Name: "updated"}))
				check("Save of a row", grants.Save(ctx, &kcGrant{ID: wide(), Name: "saved"}))
				check("Save of none", grants.Save(ctx, &kcGrant{ID: kcScope{"s": "1"}, Name: "new"}))
				check("Upsert", grants.Upsert(ctx, &kcGrant{ID: wide(), Name: "upserted"}, query.OnConflict("id").DoUpdate("name")))
				byQuery := query.NewRepo[kcGrant](b.db)
				if got, err := byQuery.Get(ctx, wide()); err != nil || got.Name != "upserted" {
					t.Errorf("query Get = %+v, %v; want the upserted row", got, err)
				}
				check("query Update", byQuery.Update(ctx, &kcGrant{ID: wide(), Name: "again"}))
				check("query Delete", byQuery.Delete(ctx, kcScope{"s": "1"}))
				check("Delete", grants.Delete(ctx, &kcGrant{ID: wide()}))
				if n, err := grants.Count(ctx); err != nil || n != 1 {
					t.Errorf("%d rows are left, %v; want 1", n, err)
				}
			})
			t.Run("composite key", func(t *testing.T) {
				marks := orm.NewRepo[kcMark](b.db)
				check("Create", marks.Create(ctx, &kcMark{Area: "x", Path: []int{1, 2}, Name: "a"}))
				check("Create", marks.Create(ctx, &kcMark{Area: "x", Path: []int{1, 3}, Name: "b"}))
				check("Update", marks.Update(ctx, &kcMark{Area: "x", Path: []int{1, 3}, Name: "c"}))
				if got, err := marks.Get(ctx, "x", []int{1, 3}); err != nil || got.Name != "c" {
					t.Errorf("Get = %+v, %v", got, err)
				}
				check("Delete", marks.Delete(ctx, &kcMark{Area: "x", Path: []int{1, 2}}))
			})
			t.Run("relations", func(t *testing.T) {
				old := kcTag{ID: []byte("old"), Name: "old"}
				check("Create", tags.Create(ctx, &old))
				key := wide()
				g := kcGrant{
					ID: key, Name: "graph",
					Uses:   []kcUse{{Note: "one"}, {Note: "two"}},
					Latest: &kcFinal{},
				}
				g.Tags = []kcTag{old} // linked: a key that is set names a row
				check("CreateWithRelations", grants.CreateWithRelations(ctx, &g))
				if id := g.Uses[1].GrantID; id == nil || !maps.Equal(*id, wide()) {
					t.Errorf("the child's key is %v", id)
				}
				missing := kcGrant{ID: kcScope{"q": "1"}, Tags: []kcTag{{ID: []byte("nope")}}}
				if err := grants.CreateWithRelations(ctx, &missing); !errors.Is(err, liteorm.ErrNoRows) {
					t.Errorf("CreateWithRelations with a tag that doesn't exist: %v", err)
				}
				other := kcGrant{ID: kcScope{"o": "1"}, Name: "other"}
				check("Create", grants.Create(ctx, &other))

				roots := []kcGrant{{ID: wide()}, {ID: kcScope{"o": "1"}}}
				check("Load has-many", orm.Load[kcGrant, kcUse](ctx, b.db, roots, "Uses", orm.LoadOrderBy(query.Asc(query.Col[string]("note")))))
				check("Load has-one", orm.Load[kcGrant, kcFinal](ctx, b.db, roots, "Latest"))
				check("Load many-to-many", orm.Load[kcGrant, kcTag](ctx, b.db, roots, "Tags"))
				check("LoadPath belongs-to", orm.LoadPath(ctx, b.db, roots, "Uses.Grant"))
				if r := roots[0]; len(r.Uses) != 2 || r.Uses[0].Grant == nil || r.Uses[0].Grant.Name != "graph" || r.Latest == nil ||
					len(r.Tags) != 1 || !bytes.Equal(r.Tags[0].ID, []byte("old")) {
					t.Errorf("loaded %+v", r)
				}
				if r := roots[1]; len(r.Uses) != 0 || r.Latest != nil || len(r.Tags) != 0 {
					t.Errorf("the other owner got %+v", r)
				}

				uses, err := orm.AssociationOf[kcGrant, kcUse](b.db, &other, "Uses")
				if err != nil {
					t.Fatal(err)
				}
				count := func(want int64) {
					t.Helper()
					if n, err := uses.Count(ctx); err != nil || n != want {
						t.Errorf("Count = %d, %v; want %d", n, err, want)
					}
				}
				first, second := &g.Uses[0], &g.Uses[1]
				check("Attach", uses.Attach(ctx, first, second))
				if first.GrantID == nil || !maps.Equal(*first.GrantID, other.ID) {
					t.Errorf("Attach set %v", first.GrantID)
				}
				count(2)
				check("Detach", uses.Detach(ctx, first))
				count(1)
				check("Clear", uses.Clear(ctx))
				count(0)
				linked, err := orm.AssociationOf[kcGrant, kcTag](b.db, &other, "Tags")
				if err != nil {
					t.Fatal(err)
				}
				check("Attach a tag", linked.Attach(ctx, &old))
				check("Attach it again", orm.Attach(ctx, b.db, &other, "Tags", &old))
				if n, err := linked.Count(ctx); err != nil || n != 1 {
					t.Errorf("Count = %d, %v; want 1", n, err)
				}
				check("Detach", orm.Detach(ctx, b.db, &other, "Tags", &old))
				check("Clear", linked.Clear(ctx))
				got, err := query.Select[kcTag](b.db).Filter(query.Col[[]byte]("id").Eq([]byte("old"))).All(ctx)
				if err != nil || len(got) != 1 || got[0].Name != "old" {
					t.Errorf("a filter on the key gives %+v, %v", got, err)
				}
			})
			if changes, err := orm.Diff[kcGrant](ctx, b.db); err != nil || !changes.Empty() {
				t.Errorf("Diff after AutoMigrate = %+v, %v; want none", changes, err)
			}
		})
	}
}
