package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
)

type umBlank struct{ ID int64 }

func (umBlank) TableName() string { return "" }

// A model without a table name is an error, not a table named "".
func TestModelWithoutTableName(t *testing.T) {
	ctx := context.Background()
	type unnamed = struct{ ID int64 }
	for _, b := range liveBackends(t) {
		db := b.db
		_, diffErr := orm.Diff[unnamed](ctx, db)
		for name, err := range map[string]error{
			"AutoMigrate":    orm.AutoMigrate[unnamed](ctx, db),
			"AutoMigrateAll": orm.AutoMigrateAll(ctx, db, []any{unnamed{}}),
			"Diff":           diffErr,
			"Create":         orm.NewRepo[unnamed](db).Create(ctx, &unnamed{}),
			"empty name":     orm.AutoMigrate[umBlank](ctx, db),
		} {
			if err == nil || !strings.Contains(err.Error(), "has no table name") {
				t.Errorf("%s: %s: %v", b.id, name, err)
			}
		}
	}
}
