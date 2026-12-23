package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

type jsonColumnDoc struct {
	ID   int64             `orm:"id,pk,noauto"`
	Meta map[string]string `orm:"meta,type:json,codec:json"`
}

func (jsonColumnDoc) TableName() string { return "json_column_docs" }

// TestJSONColumnSettles: a json column AutoMigrate created is no drift, whatever
// type the server's catalog reports for it, and holds a value written through a
// codec.
func TestJSONColumnSettles(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatJSON) {
				t.Skip("no JSON column type")
			}
			dropTables(t, b.db, "json_column_docs")
			t.Cleanup(func() { dropTables(t, b.db, "json_column_docs") })
			if err := orm.AutoMigrate[jsonColumnDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[jsonColumnDoc](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff of a freshly migrated table = %+v, %v; want empty", ch, err)
			}
			if up, down, err := orm.GenerateMigration[jsonColumnDoc](ctx, b.db); err != nil || up != "" || down != "" {
				t.Errorf("GenerateMigration = %q, %q, %v; want nothing", up, down, err)
			}
			repo := orm.NewRepo[jsonColumnDoc](b.db)
			if err := repo.Create(ctx, &jsonColumnDoc{ID: 1, Meta: map[string]string{"k": "v"}}); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, int64(1)); err != nil || got.Meta["k"] != "v" {
				t.Errorf("Get = %+v, %v; want the stored value", got, err)
			}
		})
	}
}
