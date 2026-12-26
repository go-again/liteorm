package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
)

type ccpBare struct {
	ID    int64
	First string `orm:"first,type:varchar(20)"`
	Last  string `orm:"last,type:varchar(20)"`
}

type ccpRow struct {
	ID    int64
	First string `orm:"first,type:varchar(20)"`
	Last  string `orm:"last,type:varchar(20)"`
	Full  string `orm:"full_name,type:varchar(50),readonly"`
}

func (ccpBare) TableName() string { return "ccp_rows" }
func (ccpRow) TableName() string  { return "ccp_rows" }

// TestComputedColumn: a column the database computes from others is one of the table's, so
// a model that has it migrates onto the table without a change, and reads it.
func TestComputedColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ccp_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ccp_rows") })
			if err := orm.AutoMigrate[ccpBare](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mustExec(t, b.db, map[string]string{
				"sqlite":   "ALTER TABLE ccp_rows ADD COLUMN full_name varchar(50) GENERATED ALWAYS AS (first || ' ' || last) VIRTUAL",
				"postgres": "ALTER TABLE ccp_rows ADD COLUMN full_name varchar(50) GENERATED ALWAYS AS (first || ' ' || last) STORED",
				"mysql":    "ALTER TABLE ccp_rows ADD COLUMN full_name varchar(50) GENERATED ALWAYS AS (concat(first, ' ', last)) STORED",
				"mssql":    "ALTER TABLE ccp_rows ADD full_name AS CAST(CONCAT(first, ' ', last) AS varchar(50))",
			}[b.db.Dialect().Name()])
			if diff, err := orm.Diff[ccpRow](ctx, b.db); err != nil || !diff.Empty() {
				t.Errorf("diff %+v, %v", diff, err)
			}
			if err := orm.AutoMigrate[ccpRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			rows := orm.NewRepo[ccpRow](b.db)
			v := ccpRow{First: "Ada", Last: "King"}
			if err := rows.Create(ctx, &v); err != nil {
				t.Fatal(err)
			}
			if got, err := rows.Get(ctx, v.ID); err != nil || got.Full != "Ada King" {
				t.Errorf("read %+v, %v", got, err)
			}
			v.Last = "Lovelace"
			if err := rows.Update(ctx, &v); err != nil {
				t.Fatal(err)
			}
			if got, err := rows.Get(ctx, v.ID); err != nil || got.Full != "Ada Lovelace" {
				t.Errorf("read %+v, %v", got, err)
			}
		})
	}
}
