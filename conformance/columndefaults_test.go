package conformance_test

import (
	"context"
	"testing"
	"time"

	"liteorm.org/conformance"
	"liteorm.org/orm"
)

const defaultsTable = "column_defaults"

type portableDefaults struct {
	ID        int64     `orm:"id,pk,noauto"`
	Active    bool      `orm:"active,notnull,default:'1'"`
	Hidden    bool      `orm:"hidden,notnull,default:'0'"`
	CreatedAt time.Time `orm:"created_at,notnull,default:(CURRENT_TIMESTAMP)"`
}

func (portableDefaults) TableName() string { return defaultsTable }

type trueDefault struct {
	ID     int64 `orm:"id,pk,noauto"`
	Active bool  `orm:"active,default:true"`
}

func (trueDefault) TableName() string { return defaultsTable }

type oneDefault struct {
	ID     int64 `orm:"id,pk,noauto"`
	Active bool  `orm:"active,default:1"`
}

func (oneDefault) TableName() string { return defaultsTable }

type bareTimestampDefault struct {
	ID        int64     `orm:"id,pk,noauto"`
	CreatedAt time.Time `orm:"created_at,default:CURRENT_TIMESTAMP"`
}

func (bareTimestampDefault) TableName() string { return defaultsTable }

// TestColumnDefaultSpellings: a boolean default quoted as '1' or '0', and a
// parenthesized CURRENT_TIMESTAMP, work on every backend; the bare spellings
// reach the server as written, and each has a backend that refuses it.
func TestColumnDefaultSpellings(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, defaultsTable)
			t.Cleanup(func() { dropTables(t, b.db, defaultsTable) })
			if err := orm.AutoMigrate[portableDefaults](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mustExec(t, b.db, "INSERT INTO "+defaultsTable+" (id) VALUES (1)")
			got, err := orm.NewRepo[portableDefaults](b.db).First(ctx)
			if err != nil || !got.Active || got.Hidden || got.CreatedAt.IsZero() {
				t.Errorf("defaults = %+v, %v; want active, not hidden, and a creation time", got, err)
			}
			for _, c := range []struct {
				spelling string
				model    any
				refused  conformance.BackendID
			}{
				{"true", trueDefault{}, conformance.BackendMSSQL},
				{"1", oneDefault{}, conformance.BackendPostgres},
				{"CURRENT_TIMESTAMP", bareTimestampDefault{}, conformance.BackendMySQL},
			} {
				dropTables(t, b.db, defaultsTable)
				err := orm.AutoMigrateAll(ctx, b.db, []any{c.model})
				if refused := b.id == c.refused; (err != nil) != refused {
					t.Errorf("default:%s = %v; want refused = %v", c.spelling, err, refused)
				}
			}
		})
	}
}
