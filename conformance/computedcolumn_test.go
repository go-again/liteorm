package conformance_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/gen"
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

// TestGeneratedModelOfComputedColumn: a model that gen.FromDB makes from a table leaves the
// columns that the database computes to it.
func TestGeneratedModelOfComputedColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ccp_sums")
			t.Cleanup(func() { dropTables(t, b.db, "ccp_sums") })
			stamp, wantStamp, bigint := "", "", ""
			switch b.db.Dialect().Name() {
			case "mssql":
				mustExec(t, b.db, "CREATE TABLE ccp_sums (id BIGINT IDENTITY PRIMARY KEY, a BIGINT NOT NULL, twice AS a * 2, [index] AS a + 1 PERSISTED, stamp ROWVERSION)")
				stamp, wantStamp = "stamp", "`orm:\"stamp,type:rowversion,readonly\"`"
			case "postgres":
				mustExec(t, b.db, `CREATE TABLE ccp_sums (id BIGSERIAL PRIMARY KEY, a BIGINT NOT NULL, twice BIGINT GENERATED ALWAYS AS (a * 2) STORED, "index" BIGINT GENERATED ALWAYS AS (a + 1) STORED)`)
			case "sqlite":
				bigint = ",type:bigint" // an int64 field is an INTEGER
				mustExec(t, b.db, `CREATE TABLE ccp_sums (id INTEGER PRIMARY KEY, a BIGINT NOT NULL, twice BIGINT GENERATED ALWAYS AS (a * 2), "index" BIGINT AS (a + 1) STORED)`)
			default:
				mustExec(t, b.db, "CREATE TABLE ccp_sums (id BIGINT AUTO_INCREMENT PRIMARY KEY, a BIGINT NOT NULL, twice BIGINT GENERATED ALWAYS AS (a * 2) VIRTUAL, `index` BIGINT GENERATED ALWAYS AS (a + 1) STORED)")
			}
			models, err := gen.FromDB(ctx, b.db, "ccp_sums")
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := gen.WriteModels(&buf, "models", models...); err != nil {
				t.Fatal(err)
			}
			src := strings.Join(strings.Fields(buf.String()), " ")
			wantA := "A int64 `db:\"a\"`"
			if bigint != "" {
				wantA = "A int64 `orm:\"a" + bigint + "\"`"
			}
			for _, want := range []string{"ID int64 `db:\"id,pk\"`", wantA, "Twice *int64 `orm:\"twice" + bigint + ",readonly\"`", "Index *int64 `orm:\"column:index" + bigint + ",readonly\"`", stamp, wantStamp} {
				if !strings.Contains(strings.ToLower(src), strings.ToLower(want)) {
					t.Errorf("the generated model has no %s:\n%s", want, buf.String())
				}
			}
			full, err := orm.IntrospectColumns(ctx, b.db, "ccp_sums")
			if err != nil {
				t.Fatal(err)
			}
			all, err := orm.IntrospectAllColumns(ctx, b.db)
			if err != nil || len(all["ccp_sums"]) != len(full) || !slices.ContainsFunc(full, func(c orm.ColumnInfo) bool { return c.Name == "twice" }) {
				t.Errorf("columns %+v, of all tables %+v, %v", full, all["ccp_sums"], err)
			}
		})
	}
}
