package gen

import (
	"database/sql"
	"database/sql/driver"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"liteorm.org/internal/scan"
	"liteorm.org/orm"
)

type portNote struct {
	ID       int64
	MemberID int64
	Text     string
}

// portMoney is a struct that converts itself.
type portMoney struct{ Cents int64 }

func (m *portMoney) Scan(any) error { return nil }

func (m portMoney) Value() (driver.Value, error) { return m.Cents, nil }

// TestPortSourceRelationOrColumn: a struct field ports as a column or as an
// association exactly as orm reads its original gorm tag, and a struct only
// stored in a column is no model: a column name or an
// option only a column takes makes it a column, unless a relation option
// (foreignKey, …) is beside it; a slice of Scanners is a column unless a
// relation option makes it an association; a field that holds no struct, or a
// struct that converts itself, is a column whatever its tags.
func TestPortSourceRelationOrColumn(t *testing.T) {
	src := "package m\n\nimport (\n\t\"database/sql\"\n\t\"database/sql/driver\"\n)\n\n" +
		"type Note struct {\n\tID       int64\n\tMemberID int64\n\tText     string\n}\n\n" +
		"type Theme struct{ Color string }\n\n" +
		"type Money struct{ Cents int64 }\n\n" +
		"func (m *Money) Scan(src any) error { return nil }\n\n" +
		"func (m Money) Value() (driver.Value, error) { return m.Cents, nil }\n\n" +
		"type Member struct {\n" +
		"\tID        int64\n" +
		"\tNamed     Note               `gorm:\"column:named_note\"`\n" +
		"\tNamedRel  []Note             `gorm:\"column:named_rel;foreignKey:MemberID\"`\n" +
		"\tTyped     Note               `gorm:\"type:json\"`\n" +
		"\tTypedRel  []Note             `gorm:\"type:json;foreignKey:MemberID\"`\n" +
		"\tStrict    *Note              `gorm:\"not null\"`\n" +
		"\tStrictRel []Note             `gorm:\"not null;foreignKey:MemberID\"`\n" +
		"\tLabels    []sql.NullString\n" +
		"\tTagged    []sql.NullString   `gorm:\"type:text[]\"`\n" +
		"\tLabelsRel []sql.NullString   `gorm:\"foreignKey:MemberID\"`\n" +
		"\tNotes     []Note\n" +
		"\tIDs       []int64            `gorm:\"foreignKey:MemberID\"`\n" +
		"\tNick      sql.NullString     `gorm:\"foreignKey:MemberID\"`\n" +
		"\tLook      Theme              `gorm:\"type:json\"`\n" +
		"\tPrice     Money\n" +
		"\tPrices    []Money\n" +
		"\tPriceRel  Money              `gorm:\"foreignKey:MemberID\"`\n" +
		"\tPricesRel []Money            `gorm:\"foreignKey:MemberID\"`\n" +
		"}\n"
	tags, out := portedTags(t, src, "Member")
	want := map[string]string{
		"Named":     `orm:"named_note"`,
		"NamedRel":  `orm:"fk:MemberID"`,
		"Typed":     `orm:"typed,type:json"`,
		"TypedRel":  `orm:"type:json,fk:MemberID"`,
		"Strict":    `orm:"strict,notnull"`,
		"StrictRel": `orm:"notnull,fk:MemberID"`,
		"Tagged":    `orm:"tagged,type:text[]"`,
		"LabelsRel": `orm:"fk:MemberID"`,
		"ID":        `orm:"id,omitzero"`,
		"IDs":       `orm:"ids,fk:MemberID"`,
		"Nick":      `orm:"nick,fk:MemberID"`,
		"Look":      `orm:"look,type:json"`,
		"PriceRel":  `orm:"price_rel,fk:MemberID"`,
		"PricesRel": `orm:"fk:MemberID"`,
	}
	if !maps.Equal(tags, want) {
		t.Errorf("ported tags %v, want %v\n%s", tags, want, out)
	}
	for _, typ := range []string{"Theme", "Money"} {
		if strings.Contains(out, "func ("+typ+") TableName") {
			t.Errorf("%s, stored only in a column, was ported as a model:\n%s", typ, out)
		}
	}

	original := fieldTags(t, src, "Member")
	types := map[string]reflect.Type{
		"Named": reflect.TypeFor[portNote](), "NamedRel": reflect.TypeFor[[]portNote](),
		"Typed": reflect.TypeFor[portNote](), "TypedRel": reflect.TypeFor[[]portNote](),
		"Strict": reflect.TypeFor[*portNote](), "StrictRel": reflect.TypeFor[[]portNote](),
		"Labels": reflect.TypeFor[[]sql.NullString](), "Tagged": reflect.TypeFor[[]sql.NullString](),
		"LabelsRel": reflect.TypeFor[[]sql.NullString](), "Notes": reflect.TypeFor[[]portNote](),
		"IDs": reflect.TypeFor[[]int64](), "Nick": reflect.TypeFor[sql.NullString](),
		"Price": reflect.TypeFor[portMoney](), "Prices": reflect.TypeFor[[]portMoney](),
		"PriceRel": reflect.TypeFor[portMoney](), "PricesRel": reflect.TypeFor[[]portMoney](),
	}
	relations := map[string]bool{"NamedRel": true, "TypedRel": true, "StrictRel": true, "LabelsRel": true, "Notes": true, "PricesRel": true}
	id := reflect.StructField{Name: "ID", Type: reflect.TypeFor[int64]()}
	for _, name := range slices.Sorted(maps.Keys(types)) {
		orig := reflect.StructField{Name: name, Type: types[name], Tag: reflect.StructTag(original[name])}
		ported := reflect.StructField{Name: name, Type: types[name], Tag: reflect.StructTag(tags[name])}
		if got := scan.IsRelationField(orig); got != relations[name] {
			t.Errorf("%s %s: original read as an association: %v, want %v", name, orig.Tag, got, relations[name])
		}
		if got := scan.IsRelationField(ported); got != relations[name] {
			t.Errorf("%s %s: port read as an association: %v, want %v\n%s", name, ported.Tag, got, relations[name], out)
		}
		os, oerr := orm.SchemaOfType(reflect.StructOf([]reflect.StructField{id, orig}))
		ps, perr := orm.SchemaOfType(reflect.StructOf([]reflect.StructField{id, ported}))
		if (oerr == nil) != (perr == nil) {
			t.Errorf("%s: the original reads with %v, the port with %v\n%s", name, oerr, perr, out)
			continue
		}
		if oerr != nil {
			continue // a struct column that converts no value: a model error either way
		}
		if oc, pc := schemaColumns(os), schemaColumns(ps); !slices.Equal(oc, pc) {
			t.Errorf("%s: the original has columns %v, the port %v", name, oc, pc)
		}
		if or, pr := os.Relations[name], ps.Relations[name]; (or == nil) != (pr == nil) || or != nil && (or.Kind != pr.Kind || or.OwnerKey != pr.OwnerKey || or.TargetKey != pr.TargetKey) {
			t.Errorf("%s: the original has relation %+v, the port %+v", name, or, pr)
		}
	}
}

// fieldTags returns the raw tag of each tagged field of the struct typ in src,
// by field name.
func fieldTags(t *testing.T, src, typ string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "m.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	tags := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != typ {
			return true
		}
		for _, fl := range ts.Type.(*ast.StructType).Fields.List {
			if fl.Tag != nil {
				tags[fl.Names[0].Name], _ = strconv.Unquote(fl.Tag.Value)
			}
		}
		return false
	})
	return tags
}

func schemaColumns(s *orm.Schema) []string {
	var cols []string
	for _, f := range s.Fields {
		cols = append(cols, f.Column)
	}
	return cols
}
