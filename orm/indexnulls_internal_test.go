package orm

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type nullsPlaced struct {
	ID    int64
	Due   *int64 `orm:"due,index::nullslast,index:ix_pair:2:desc:nullsfirst:length=5,index:ix_plain"`
	Title string `orm:"title,index:ix_pair:1,uniqueindex:ux_title:nullsfirst,index:ix_title,index:ix_same:nullsfirst"`
	Done  *int64 `gorm:"column:done;index:ix_done,sort:desc,nullsFirst;index:ix_done_asc, NullsLast;uniqueIndex:ux_done,nullsLast,where:done > 0"`
}

func (nullsPlaced) TableName() string { return "nulls_placed" }

// TestIndexNullsOptions: nullsfirst and nullslast, in both tags, place the NULLs of a key column
// in an index of Postgres, and are an error on a database that has one place for them.
func TestIndexNullsOptions(t *testing.T) {
	s, err := SchemaOf[nullsPlaced]()
	if err != nil {
		t.Fatal(err)
	}
	specs, err := modelIndexSpecs(s, sqlgen.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, spec := range specs {
		stmt, err := createIndexSQL(sqlgen.Postgres, spec)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.ReplaceAll(stmt, `"`, ""))
	}
	slices.Sort(got)
	// ix_same is left out beside ux_title, which has the same order, and ix_title is not.
	want := []string{
		"CREATE INDEX ix_done ON nulls_placed (done DESC)",
		"CREATE INDEX ix_done_asc ON nulls_placed (done)",
		"CREATE INDEX ix_nulls_placed_due ON nulls_placed (due)",
		"CREATE INDEX ix_pair ON nulls_placed (title, due DESC)",
		"CREATE INDEX ix_plain ON nulls_placed (due NULLS FIRST)",
		"CREATE INDEX ix_title ON nulls_placed (title)",
		"CREATE UNIQUE INDEX ux_done ON nulls_placed (done) WHERE done > 0",
		"CREATE UNIQUE INDEX ux_title ON nulls_placed (title NULLS FIRST)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
		if _, err := modelIndexSpecs(s, d); !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "nullsfirst or nullslast") {
			t.Errorf("%s: %v", d.Name(), err)
		}
	}
}

func TestIndexNullsOptionErrors(t *testing.T) {
	for tag, want := range map[string]string{
		`orm:"a,index:nullslast"`:                         "write index::nullslast for the field's own index",
		`orm:"a,index:ix,nullsfirst"`:                     "is an index sub-option",
		`orm:"a,index:ix:nullslast:desc"`:                 "is not an integer",
		`orm:"a,index:ix:nullslast,index:ix"`:             "different places of NULLs",
		`gorm:"index:ix,nullsLast:true"`:                  "index option nullsLast takes no value",
		`gorm:"index:ix,nullsFirst;index:ix,priority:10"`: "different places of NULLs",
	} {
		typ := reflect.StructOf([]reflect.StructField{{Name: "ID", Type: reflect.TypeFor[int64]()}, {Name: "A", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)}})
		if _, err := buildSchema(typ); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tag, err, want)
		}
	}
}
