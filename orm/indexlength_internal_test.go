package orm

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type ilGorm struct {
	ID        int64
	Owner     int64  `gorm:"uniqueIndex:ux_owner_key,priority:1"`
	Key       string `gorm:"type:text;uniqueIndex:ux_owner_key,priority:2,length:20"`
	Bio       string `gorm:"type:text;index:,length:30"`
	Name      string `gorm:"index:ix_name,length:0"`
	DeletedAt sql.NullTime
}

func (ilGorm) TableName() string { return "il" }

type ilOrm struct {
	ID        int64
	Owner     int64  `orm:"owner,uniqueindex:ux_owner_key:1"`
	Key       string `orm:"key,type:text,uniqueindex:ux_owner_key:2:length=20"`
	Bio       string `orm:"bio,type:text,index::length=30"`
	Name      string `orm:"name,index:ix_name:length=0"`
	DeletedAt sql.NullTime
}

func (ilOrm) TableName() string { return "il" }

type ilSoftDelete struct {
	ID        int64
	Key       string       `orm:"key,type:text,uniqueindex:ux_key:desc:length=20"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ilSoftDelete) TableName() string { return "il" }

// A length option makes a prefix index where the dialect has those, and is left out
// of the index elsewhere, in both tags alike.
func TestIndexLengthSQL(t *testing.T) {
	indexes := func(t *testing.T, s *Schema, err error, d dialect.Dialect) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out, err := indexSQL(s, d)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	mysql := []string{
		"CREATE INDEX `ix_il_bio` ON `il` (`bio` (30))",
		"CREATE INDEX `ix_name` ON `il` (`name`)",
		"CREATE UNIQUE INDEX `ux_owner_key` ON `il` (`owner`, `key` (20))",
	}
	for name, resolve := range map[string]func() (*Schema, error){"gorm": SchemaOf[ilGorm], "orm": SchemaOf[ilOrm]} {
		s, err := resolve()
		if got := indexes(t, s, err, sqlgen.MySQL); !slices.Equal(got, mysql) {
			t.Errorf("%s: %q, want %q", name, got, mysql)
		}
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
			for _, q := range indexes(t, s, err, d) {
				if strings.Contains(q, "20") || strings.Contains(q, "30") {
					t.Errorf("%s: %s has a prefix length: %s", name, d.Name(), q)
				}
			}
		}
		for _, ix := range s.Indexes {
			if want := map[string][]int{"ux_owner_key": {0, 20}, "ix_il_bio": {30}}[ix.Name]; !slices.Equal(ix.PrefixLengths, want) {
				t.Errorf("%s: index %s: PrefixLengths = %v, want %v", name, ix.Name, ix.PrefixLengths, want)
			}
		}
	}
	s, err := SchemaOf[ilSoftDelete]()
	if got, want := indexes(t, s, err, sqlgen.MySQL)[1], "CREATE UNIQUE INDEX `ux_key` ON `il` ((CASE WHEN `deleted_at` IS NULL THEN LEFT(`key`, 20) ELSE NULL END) DESC)"; got != want {
		t.Errorf("soft delete: %s, want %s", got, want)
	}
}

func TestIndexLengthTagErrors(t *testing.T) {
	for tag, want := range map[string]string{
		"c,index:ix:length=x":           `index length "x" is not a whole number`,
		"c,index:ix:length=-1":          `index length "-1" is not a whole number`,
		"c,index:length=10":             `write index::length=10 for the length of the field's own index`,
		"c,index:ix:length=10:2":        `index priority "length=10" is not an integer`,
		"c,index:ix:2:up:length=10":     `index direction "up" is not asc or desc`,
		"c,index:ix:desc,index:ix:desc": "",
	} {
		_, err := ormIndexDecls("F", tag)
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", tag, err, want)
		}
	}
	for _, v := range []string{"ix,length:x", "ix,length:-1", "ix,length:"} {
		if _, err := parseGormIndexValue("F", v); err == nil || !strings.Contains(err.Error(), "is not a whole number") {
			t.Errorf("%s: err = %v", v, err)
		}
	}
	type twice struct {
		ID int64
		A  string `gorm:"index:ix,length:10;index:ix,length:20"`
	}
	if _, err := SchemaOf[twice](); err == nil || !strings.Contains(err.Error(), `field A is listed twice in index "ix" with different lengths`) {
		t.Errorf("two lengths: err = %v", err)
	}
}

func TestSamePrefix(t *testing.T) {
	spec := func(unique bool, prefix ...int) indexSpec {
		return indexSpec{Columns: []string{"a", "b"}, Unique: unique, Prefix: prefix}
	}
	for _, c := range []struct {
		name        string
		live, model indexSpec
		want        bool
		difference  string
		kept        bool // replacing it is refused
	}{
		{"none", spec(true), spec(true), true, "", false},
		{"equal", spec(true, 0, 10), spec(true, 0, 10), true, "", false},
		{"zero and none", spec(true, 0, 0), spec(true), true, "", false},
		{"other length", spec(true, 0, 10), spec(true, 0, 20), false, "key: live prefix length b(10), model prefix length b(20)", false},
		{"other column", spec(false, 10, 0), spec(false, 0, 10), false, "key: live prefix length a(10), model prefix length b(10)", false},
		{"live is whole", spec(false), spec(false, 5, 10), false, "key: live whole columns, model prefix length a(5) and prefix length b(10)", false},
		{"undeclared on a unique index", spec(true, 0, 10), spec(true), false, "key: live prefix length b(10), model whole columns", true},
		{"undeclared on a plain index", spec(false, 0, 10), spec(false), true, "", false},
	} {
		if got := samePrefix(c.live, c.model); got != c.want {
			t.Errorf("%s: samePrefix = %v, want %v", c.name, got, c.want)
		}
		if got := indexDifference(c.live, c.model, foldAll); got != c.difference {
			t.Errorf("%s: difference %q, want %q", c.name, got, c.difference)
		}
		if got := keptBecause(sqlgen.MySQL, c.live, c.model); (got != "") != c.kept {
			t.Errorf("%s: kept %q", c.name, got)
		}
	}
}

// A foreign key is not served by an index that holds a prefix of its columns.
func TestForeignKeyNeedsWholeColumns(t *testing.T) {
	own := referencingKey{cols: []string{"a"}}
	parent := referencingKey{cols: []string{"a"}, table: "child"}
	for prefix, want := range map[int]bool{0: true, 10: false} {
		spec := indexSpec{Columns: []string{"a"}, Unique: true, Prefix: []int{prefix}}
		if own.servedBy(spec) != want || parent.servedBy(spec) != want {
			t.Errorf("prefix %d: served = %v, %v; want %v", prefix, own.servedBy(spec), parent.servedBy(spec), want)
		}
	}
	if longer := (indexSpec{Columns: []string{"a", "b"}, Prefix: []int{0, 10}}); !own.servedBy(longer) {
		t.Error("a prefix after the foreign key's columns does not matter")
	}
}
