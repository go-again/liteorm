package conformance_test

import (
	"context"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type mrRow struct {
	ID        int64      `orm:"id,pk"`
	Name      string     `orm:"name"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (mrRow) TableName() string { return "mr_rows" }

// TestMatchedRowsAllBackends: rows affected counts the rows a write matched,
// not only the rows whose values it changed, on every backend. Rewriting a row
// with its current values succeeds through every orm write, and a raw UPDATE or
// a query.Update that matches one unchanged row reports 1.
func TestMatchedRowsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS mr_rows")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS mr_rows") })
			if err := orm.AutoMigrate[mrRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[mrRow](b.db)
			row := &mrRow{ID: 1, Name: "same"}
			if err := repo.Create(ctx, row); err != nil {
				t.Fatal(err)
			}

			if err := repo.Update(ctx, row); err != nil {
				t.Errorf("Update of an unchanged row: %v", err)
			}
			if err := repo.Save(ctx, row); err != nil {
				t.Errorf("Save of an unchanged row: %v", err)
			}
			if err := repo.Updates(ctx, row, "name"); err != nil {
				t.Errorf("Updates of an unchanged column: %v", err)
			}
			if err := repo.Restore(ctx, row); err != nil {
				t.Errorf("Restore of a live row: %v", err)
			}

			res, err := b.db.ExecContext(ctx, "UPDATE mr_rows SET name = 'same' WHERE id = 1")
			if err != nil {
				t.Fatal(err)
			}
			if n := res.RowsAffected(); n != 1 {
				t.Errorf("raw UPDATE of an unchanged row: RowsAffected = %d, want 1", n)
			}
			n, err := query.Update[mrRow](b.db).Set(query.Col[string]("name").To("same")).Where("id = ?", 1).Exec(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("query.Update of an unchanged row: affected = %d, want 1", n)
			}
		})
	}
}
