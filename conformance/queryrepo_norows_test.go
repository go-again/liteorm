package conformance_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

type nrRow struct {
	ID   int64
	Name string
}

func (nrRow) TableName() string { return "nr_rows" }

// TestQueryRepoMissingRowAllBackends: query.Repo.Update and Delete return
// liteorm.ErrNoRows when no row has the key, on every backend. An Update that
// rewrites an existing row with its current values matched that row, so it
// succeeds.
func TestQueryRepoMissingRowAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db,
				"DROP TABLE IF EXISTS nr_rows",
				"CREATE TABLE nr_rows (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20) NOT NULL)",
				"INSERT INTO nr_rows (id, name) VALUES (1, 'a')",
			)
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS nr_rows") })
			repo := query.NewRepo[nrRow](b.db)

			if err := repo.Update(ctx, &nrRow{ID: 99, Name: "x"}); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("Update of a missing row: %v, want ErrNoRows", err)
			}
			if err := repo.Delete(ctx, int64(99)); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("Delete of a missing row: %v, want ErrNoRows", err)
			}

			if err := repo.Update(ctx, &nrRow{ID: 1, Name: "a"}); err != nil {
				t.Errorf("Update of an unchanged row: %v", err)
			}
			if err := repo.Update(ctx, &nrRow{ID: 1, Name: "b"}); err != nil {
				t.Errorf("Update of an existing row: %v", err)
			}
			if got, err := repo.Get(ctx, int64(1)); err != nil || got.Name != "b" {
				t.Errorf("Get after Update = %+v, %v; want name b", got, err)
			}

			if err := repo.Delete(ctx, int64(1)); err != nil {
				t.Errorf("Delete of an existing row: %v", err)
			}
			if err := repo.Delete(ctx, int64(1)); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("second Delete of the same row: %v, want ErrNoRows", err)
			}
		})
	}
}
