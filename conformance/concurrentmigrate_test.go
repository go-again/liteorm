package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

type cmOrg struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Name      string       `gorm:"type:varchar(100);unique"`
	Tags      []cmTag      `orm:"m2m:cm_org_tags"`
}

func (cmOrg) TableName() string { return "cm_orgs" }

type cmTag struct {
	ID    int64
	Label string `gorm:"type:varchar(100);index"`
}

func (cmTag) TableName() string { return "cm_tags" }

// cmOrgV1 is cm_orgs before the model gained a column and its indexes.
type cmOrgV1 struct {
	ID        int64
	DeletedAt sql.NullTime
}

func (cmOrgV1) TableName() string { return "cm_orgs" }

const cmInstances = 8

// migrateTogether runs AutoMigrateAll once on each session at the same moment
// and returns the errors.
func migrateTogether(sessions []*liteorm.DB, models []any) []error {
	errs := make([]error, len(sessions))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, db := range sessions {
		wg.Go(func() {
			<-start
			errs[i] = orm.AutoMigrateAll(context.Background(), db, models)
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// TestConcurrentAutoMigrate: several instances of one application starting at
// the same time all migrate the same database, whether its tables are missing,
// lack a column and indexes, or are up to date.
func TestConcurrentAutoMigrate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cm.db")
	var handles [][]liveDB
	for range cmInstances {
		handles = append(handles, liveBackendsWith(t, path))
	}
	models := []any{cmTag{}, cmOrg{}}
	for i, b := range handles[0] {
		t.Run(string(b.id), func(t *testing.T) {
			sessions := make([]*liteorm.DB, cmInstances)
			for n := range handles {
				sessions[n] = handles[n][i].db
				if _, err := sessions[n].ExecContext(ctx, "SELECT 1"); err != nil { // connect before the race
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { dropTables(t, b.db, "cm_org_tags", "cm_orgs", "cm_tags") })
			for round := range 4 {
				dropTables(t, b.db, "cm_org_tags", "cm_orgs", "cm_tags")
				if round%2 == 1 {
					if err := orm.AutoMigrate[cmOrgV1](ctx, b.db); err != nil {
						t.Fatal(err)
					}
				}
				for n, err := range migrateTogether(sessions, models) {
					if err != nil {
						t.Errorf("round %d, instance %d: %v", round, n, err)
					}
				}
				for _, diff := range []func(context.Context, liteorm.Session) (orm.Changes, error){orm.Diff[cmTag], orm.Diff[cmOrg]} {
					if ch, err := diff(ctx, b.db); err != nil || !ch.Empty() {
						t.Errorf("round %d: Diff = %+v, %v", round, ch, err)
					}
				}
			}
			if err := orm.NewRepo[cmOrg](b.db).Create(ctx, &cmOrg{Name: "a"}); err != nil {
				t.Error(err)
			}
		})
	}
}

// cmTagRenamed is cm_tags after its model was renamed.
type cmTagRenamed struct {
	ID    int64
	Label string `gorm:"type:varchar(100);index"`
}

func (cmTagRenamed) TableName() string            { return "cm_labels" }
func (cmTagRenamed) PreviousTableNames() []string { return []string{"cm_tags"} }

// TestConcurrentAdoption: instances that start together with a renamed model
// rename its table once and keep the rows.
func TestConcurrentAdoption(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ca.db")
	var handles [][]liveDB
	for range cmInstances {
		handles = append(handles, liveBackendsWith(t, path))
	}
	for i, b := range handles[0] {
		t.Run(string(b.id), func(t *testing.T) {
			sessions := make([]*liteorm.DB, cmInstances)
			for n := range handles {
				sessions[n] = handles[n][i].db
			}
			t.Cleanup(func() { dropTables(t, b.db, "cm_labels", "cm_tags") })
			for round := range 3 {
				dropTables(t, b.db, "cm_labels", "cm_tags")
				if err := orm.AutoMigrate[cmTag](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[cmTag](b.db).Create(ctx, &cmTag{Label: "kept"}); err != nil {
					t.Fatal(err)
				}
				if round == 1 { // an empty table a build without the previous name left
					execAll(t, b.db, "CREATE TABLE cm_labels (id INTEGER)")
				}
				for n, err := range migrateTogether(sessions, []any{cmTagRenamed{}}) {
					if err != nil {
						t.Errorf("round %d, instance %d: %v", round, n, err)
					}
				}
				if n, err := orm.NewRepo[cmTagRenamed](b.db).Count(ctx); err != nil || n != 1 {
					t.Errorf("round %d: %d rows, %v, want the adopted one", round, n, err)
				}
			}
		})
	}
}

// TestConcurrentAutoMigrateInTransactions: callers that migrate inside their own
// transactions serialise on the same lock.
func TestConcurrentAutoMigrateInTransactions(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cm_tags")
			t.Cleanup(func() { dropTables(t, b.db, "cm_tags") })
			errs := make([]error, 4)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() {
					errs[i] = liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
						return orm.AutoMigrate[cmTag](ctx, tx)
					})
				})
			}
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Errorf("transaction %d: %v", i, err)
				}
			}
			if ch, err := orm.Diff[cmTag](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff = %+v, %v", ch, err)
			}
		})
	}
}

// TestConcurrentAutoMigrateSQLiteFeatures: the race also covers search sidecars
// and large-object stores, from several handles and within one pool.
func TestConcurrentAutoMigrateSQLiteFeatures(t *testing.T) {
	ctx := context.Background()
	for _, pooled := range []bool{false, true} {
		t.Run(fmt.Sprintf("OneHandle=%v", pooled), func(t *testing.T) {
			for range 5 {
				path := filepath.Join(t.TempDir(), "f.db")
				sessions := make([]*liteorm.DB, cmInstances)
				for i := range sessions {
					if pooled && i > 0 {
						sessions[i] = sessions[0]
						continue
					}
					db, err := sqlite.Open(ctx, path)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = db.Close() }()
					sessions[i] = db
				}
				for i, err := range migrateTogether(sessions, []any{cmTag{}, cmOrg{}, soDoc{}}) {
					if err != nil {
						t.Errorf("instance %d: %v", i, err)
					}
				}
				if err := orm.NewRepo[soDoc](sessions[0]).Create(ctx, &soDoc{Title: "a", Embedding: []float32{1, 2, 3}}); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
