package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/internal/capture"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// crbRow has a computed column that can't be NULL, two that are when A is negative, one that
// migrations leave out but whose default: says that the table has it, and a value that only
// a query of the program gives, which no table has.
type crbRow struct {
	ID    int64
	A     int64   `orm:"a"`
	Twice int64   `orm:"twice,readonly"`
	Root  *int64  `orm:"root,readonly"`
	Word  string  `orm:"word,type:varchar(20),readonly"`
	Plus  int64   `gorm:"column:plus;->;-:migration;default:(-)"`
	Total float64 `gorm:"column:total;->;-:migration"`
}

// crbNamed is crbRow with a key of the program.
type crbNamed struct {
	Name  string `orm:"name,pk,size:20"`
	A     int64  `orm:"a"`
	Twice int64  `orm:"twice,readonly"`
}

func (crbRow) TableName() string   { return "crb_rows" }
func (crbNamed) TableName() string { return "crb_named" }

// TestComputedReadBack: an insert sets the fields of the columns that the database computes,
// where it returns the row it wrote, whatever they held. Elsewhere they stay as they are.
func TestComputedReadBack(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "crb_rows", "crb_named")
			t.Cleanup(func() { dropTables(t, b.db, "crb_rows", "crb_named") })
			generated, null, text := " BIGINT GENERATED ALWAYS AS (%) STORED", "CASE WHEN a < 0 THEN NULL ELSE a END", " VARCHAR(20) GENERATED ALWAYS AS (CASE WHEN a < 0 THEN NULL ELSE 'some' END) STORED"
			id := map[string]string{"sqlite": "INTEGER PRIMARY KEY", "postgres": "BIGSERIAL PRIMARY KEY", "mysql": "BIGINT AUTO_INCREMENT PRIMARY KEY", "mssql": "BIGINT IDENTITY PRIMARY KEY"}[b.db.Dialect().Name()]
			if b.db.Dialect().Name() == "mssql" {
				generated, text = " AS (%)", " AS (CASE WHEN a < 0 THEN NULL ELSE 'some' END)"
			}
			as := func(expr string) string { return strings.Replace(generated, "%", expr, 1) }
			mustExec(t, b.db, "CREATE TABLE crb_rows (id "+id+", a BIGINT NOT NULL, twice"+as("a * 2")+", root"+as(null)+", word"+text+", plus"+as("a + 1")+")")
			mustExec(t, b.db, "CREATE TABLE crb_named (name VARCHAR(20) NOT NULL PRIMARY KEY, a BIGINT NOT NULL, twice"+as("a * 2")+")")
			reads := capture.ReturnsWrittenRows(b.db.Dialect())
			stale := func(a int64) *crbRow {
				return &crbRow{A: a, Twice: -1, Root: new(int64(-1)), Word: "old", Plus: -1, Total: 1.5}
			}
			check := func(what string, v *crbRow, read bool) {
				t.Helper()
				want := stale(v.A)
				if read {
					want.Twice, want.Plus, want.Root, want.Word = v.A*2, v.A+1, nil, ""
					if v.A >= 0 {
						want.Root, want.Word = new(v.A), "some"
					}
				}
				same := v.Root == want.Root || v.Root != nil && want.Root != nil && *v.Root == *want.Root
				if v.Twice != want.Twice || v.Plus != want.Plus || !same || v.Word != want.Word || v.Total != 1.5 {
					t.Errorf("%s: %+v, want %+v", what, v, want)
				}
			}
			rows := orm.NewRepo[crbRow](b.db)

			v := stale(4)
			if err := rows.Create(ctx, v); err != nil {
				t.Fatal(err)
			}
			check("Create", v, reads)
			if v.ID == 0 {
				t.Error("Create didn't set the key")
			}
			v = stale(-4)
			if err := query.NewRepo[crbRow](b.db).Insert(ctx, v); err != nil {
				t.Fatal(err)
			}
			check("Insert", v, reads)

			vs := []*crbRow{stale(5), stale(-6), stale(7)}
			if err := rows.CreateMany(ctx, vs, 0); err != nil {
				t.Fatal(err)
			}
			for _, v := range vs {
				check("CreateMany", v, reads)
			}
			vs = []*crbRow{stale(8)}
			if err := rows.CreateMany(ctx, vs, 0); err != nil {
				t.Fatal(err)
			}
			check("CreateMany of one", vs[0], reads)

			named := orm.NewRepo[crbNamed](b.db)
			twice := func(what string, v *crbNamed, read bool) {
				t.Helper()
				if want := map[bool]int64{true: v.A * 2, false: -1}[read]; v.Twice != want {
					t.Errorf("%s: %+v, want %d", what, v, want)
				}
			}
			n := &crbNamed{Name: "a", A: 1, Twice: -1}
			if err := named.Create(ctx, n); err != nil {
				t.Fatal(err)
			}
			twice("Create with a key", n, reads)
			n = &crbNamed{Name: "a", A: 2, Twice: -1}
			if err := named.Upsert(ctx, n, query.OnConflict("name").DoUpdate("a")); err != nil {
				t.Fatal(err)
			}
			twice("Upsert", n, reads)
			n = &crbNamed{Name: "a", A: 3, Twice: -1}
			if stored, err := named.CreateIfAbsent(ctx, n, "name"); err != nil || stored {
				t.Fatal(stored, err)
			}
			twice("CreateIfAbsent of a row that is there", n, false)
			ns := []*crbNamed{{Name: "b", A: 3, Twice: -1}, {Name: "c", A: 4, Twice: -1}}
			if err := named.CreateMany(ctx, ns, 0); err != nil {
				t.Fatal(err)
			}
			for _, n := range ns {
				twice("CreateMany with keys of the program", n, false)
			}
		})
	}
}
