package orm

import (
	"database/sql"
	"net/netip"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

type coTyped struct {
	ID int64
	At scPerson `gorm:"type:datetime"`
}

type coRequired struct {
	ID int64
	At *scPerson `orm:",notnull"`
}

type coIndexed struct {
	ID int64
	At []scPerson `gorm:"index"`
}

type coRelation struct {
	ID       int64
	PersonID int64
	Person   *scPerson `gorm:"not null;foreignKey:PersonID"`
}

type coPermission struct {
	ID         int64
	ScPersonID int64
	Person     *scPerson `gorm:"->;-:migration"`
}

// TestStructFieldWithColumnOption: a struct field whose tag has an option only a
// column takes is no association: the schema error names the field, its type and a
// codec instead of a missing foreign key. A relation option beside it, or a
// permission, keeps the association.
func TestStructFieldWithColumnOption(t *testing.T) {
	_, typed := SchemaOf[coTyped]()
	_, required := SchemaOf[coRequired]()
	_, indexed := SchemaOf[coIndexed]()
	for name, err := range map[string]error{"type:": typed, "notnull": required, "index": indexed} {
		if err == nil || !strings.Contains(err.Error(), "field At:") || !strings.Contains(err.Error(), "scPerson") || !strings.Contains(err.Error(), "codec:json") {
			t.Errorf("%s: %v; want an error naming the field, its type and codec:json", name, err)
		}
	}
	relation, err := SchemaOf[coRelation]()
	if err != nil || relation.Relations["Person"] == nil {
		t.Errorf("a relation option: %+v, %v; want an association", relation, err)
	}
	permission, err := SchemaOf[coPermission]()
	if err != nil || permission.Relations["Person"] == nil {
		t.Errorf("a permission: %+v, %v; want an association", permission, err)
	}
}

type coNulls struct {
	ID    int64
	Names []sql.NullString
}

// TestSliceOfScannersIsAColumn: a slice of a type that converts itself is a column
// of the schema, not a relation.
func TestSliceOfScannersIsAColumn(t *testing.T) {
	s, err := SchemaOf[coNulls]()
	if err != nil || len(s.Relations) != 0 || len(s.Fields) != 2 || s.Fields[1].Column != "names" {
		t.Errorf("schema = %+v, %v; want the columns id and names", s, err)
	}
}

type coNative struct {
	Addr   netip.Addr `orm:"addr,pk"`
	Subnet *netip.Prefix
	Typed  netip.Prefix `orm:"typed,type:inet"`
	Peers  []netip.Addr
	Text   netip.Addr `orm:"text,codec:json"`
}

// TestNativeColumnTypes: a field of a type the dialect stores by itself gets the
// dialect's column type for it, unless its tag declares one or names a codec.
func TestNativeColumnTypes(t *testing.T) {
	s, err := SchemaOf[coNative]()
	if err != nil {
		t.Fatal(err)
	}
	ddl := createTableSQL(s, sqlgen.Postgres, nil)
	for _, want := range []string{`"addr" INET PRIMARY KEY`, `"subnet" CIDR`, `"typed" inet`, `"peers" INET[]`, `"text" TEXT`} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL lacks %s:\n%s", want, ddl)
		}
	}
}
