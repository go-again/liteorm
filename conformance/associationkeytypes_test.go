package conformance_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type keyRegion struct {
	Code  string    `orm:"code,pk,type:varchar(10)"`
	Shops []keyShop `orm:"fk:region_code"`
	Tags  []keyTag  `orm:"m2m:key_region_tags"`
}

func (keyRegion) TableName() string { return "key_regions" }

type keyShop struct {
	ID         int64   `orm:"id,pk,noauto"`
	RegionCode *string `orm:"region_code,type:varchar(10)"`
}

func (keyShop) TableName() string { return "key_shops" }

type keyTag struct {
	Name string `orm:"name,pk,type:varchar(20)"`
}

func (keyTag) TableName() string { return "key_tags" }

// keyRun is identified by a DATETIME, which its steps reference.
type keyRun struct {
	At    time.Time `orm:"at,pk,type:datetime"`
	Steps []keyStep `orm:"fk:run_at"`
}

func (keyRun) TableName() string { return "key_runs" }

type keyStep struct {
	ID    int64      `orm:"id,pk,noauto"`
	RunAt *time.Time `orm:"run_at,type:datetime"`
}

func (keyStep) TableName() string { return "key_steps" }

// ofThisDatabase limits sys.dm_exec_query_stats s, which has the statements of the whole
// server, to those of the current database: other runs of the tests may be sending the same.
const ofThisDatabase = "CROSS APPLY sys.dm_exec_plan_attributes(s.plan_handle) a WHERE a.attribute = 'dbid' AND CAST(a.value AS INT) = DB_ID() "

// TestMSSQLAssociationKeysBindByDeclaredType: loading and changing an association
// sends its keys as the type their column declares: VARCHAR for a varchar key, and
// DATETIME for a datetime one, which finds its rows although the column rounds.
func TestMSSQLAssociationKeysBindByDeclaredType(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	drop := []string{
		"DROP TABLE IF EXISTS key_region_tags", "DROP TABLE IF EXISTS key_shops", "DROP TABLE IF EXISTS key_tags", "DROP TABLE IF EXISTS key_regions",
		"DROP TABLE IF EXISTS key_steps", "DROP TABLE IF EXISTS key_runs",
	}
	execAll(t, db, drop...)
	t.Cleanup(func() { execAll(t, openMSSQL(t), drop...) })
	execAll(t, db,
		"CREATE TABLE key_regions (code varchar(10) PRIMARY KEY)",
		"CREATE TABLE key_shops (id bigint PRIMARY KEY, region_code varchar(10) NULL)",
		"CREATE TABLE key_tags (name varchar(20) PRIMARY KEY)",
		"CREATE TABLE key_region_tags (key_region_id varchar(10), key_tag_id varchar(20), PRIMARY KEY (key_region_id, key_tag_id))",
		"CREATE TABLE key_runs (at datetime PRIMARY KEY)",
		"CREATE TABLE key_steps (id bigint PRIMARY KEY, run_at datetime NULL)",
		"INSERT INTO key_regions VALUES ('eu'), ('us')", "INSERT INTO key_tags VALUES ('new')",
		"INSERT INTO key_shops VALUES (1, 'eu'), (2, 'eu'), (3, NULL)",
		"INSERT INTO key_runs VALUES ('2026-12-22T10:00:00.123'), ('2026-12-22T10:00:00.127')",
		"INSERT INTO key_steps VALUES (1, '2026-12-22T10:00:00.123'), (2, '2026-12-22T10:00:00.127'), (3, NULL)")

	// sent returns the parameter list of the last statement whose text contains s.
	sent := func(s string) string {
		t.Helper()
		var text string
		err := db.QueryRow(ctx, "SELECT TOP (1) t.text FROM sys.dm_exec_query_stats s CROSS APPLY sys.dm_exec_sql_text(s.sql_handle) t "+ofThisDatabase+"AND t.text LIKE '(@p1%' AND CHARINDEX(@p1, t.text) > 0 AND t.text NOT LIKE '%dm_exec%' ORDER BY s.last_execution_time DESC", s).Scan(&text)
		if err != nil {
			t.Fatalf("no statement with %s: %v", s, err)
		}
		params, _, _ := strings.Cut(text, "[") // the parameters and the verb come before any name
		return params
	}
	varcharOnly := func(what, stmt string) {
		t.Helper()
		if p := sent(stmt); !strings.Contains(p, " varchar(") || strings.Contains(p, "nvarchar") {
			t.Errorf("%s sends its keys as %s, want varchar", what, p)
		}
	}

	regions := []keyRegion{{Code: "eu"}, {Code: "us"}}
	if err := orm.Load[keyRegion, keyShop](ctx, db, regions, "Shops"); err != nil || len(regions[0].Shops) != 2 || len(regions[1].Shops) != 0 {
		t.Fatalf("Load Shops = %+v, %v", regions, err)
	}
	varcharOnly("Load of a has-many relation", "FROM [key_shops] WHERE [region_code] IN")

	shops, err := orm.AssociationOf[keyRegion, keyShop](db, &regions[1], "Shops")
	if err != nil {
		t.Fatal(err)
	}
	if err := shops.Attach(ctx, &keyShop{ID: 3}); err != nil {
		t.Fatal(err)
	}
	varcharOnly("Attach", "UPDATE [key_shops] SET [region_code]")
	if n, err := shops.Count(ctx); err != nil || n != 1 {
		t.Errorf("Count = %d, %v; want 1", n, err)
	}
	if err := shops.Clear(ctx); err != nil {
		t.Error(err)
	}

	tags, err := orm.AssociationOf[keyRegion, keyTag](db, &regions[0], "Tags")
	if err != nil {
		t.Fatal(err)
	}
	if err := tags.Attach(ctx, &keyTag{Name: "new"}); err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[keyRegion, keyTag](ctx, db, regions, "Tags"); err != nil || len(regions[0].Tags) != 1 {
		t.Fatalf("Load Tags = %+v, %v", regions, err)
	}
	varcharOnly("Load of a many-to-many relation", "JOIN [key_region_tags]")
	if err := tags.Detach(ctx, &keyTag{Name: "new"}); err != nil {
		t.Error(err)
	}
	varcharOnly("Delete of a link", "DELETE FROM [key_region_tags]")

	runs, err := query.Select[keyRun](db).OrderBy(query.Asc(query.Col[time.Time]("at"))).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.Load[keyRun, keyStep](ctx, db, runs, "Steps"); err != nil {
		t.Fatal(err)
	}
	for i, r := range runs {
		if len(r.Steps) != 1 || r.Steps[0].ID != int64(i+1) {
			t.Errorf("run %s has steps %+v, want step %d", r.At.Format("15:04:05.000"), r.Steps, i+1)
		}
	}
	steps, err := orm.AssociationOf[keyRun, keyStep](db, &runs[0], "Steps")
	if err != nil {
		t.Fatal(err)
	}
	if err := steps.Attach(ctx, &keyStep{ID: 3}); err != nil {
		t.Fatal(err)
	}
	if n, err := steps.Count(ctx); err != nil || n != 2 {
		t.Errorf("Count by a datetime key = %d, %v; want 2", n, err)
	}
	if err := steps.Detach(ctx, &keyStep{ID: 1}); err != nil {
		t.Fatal(err)
	}
	if n, err := steps.Count(ctx); err != nil || n != 1 {
		t.Errorf("Count after Delete = %d, %v; want 1", n, err)
	}
}
