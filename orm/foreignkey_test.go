package orm

import (
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

type fktParent struct {
	ID       int64
	Same     []fktChild `orm:"fk:parent_id,onupdate:cascade"`
	Other    []fktChild `orm:"fk:other_id,ondelete:set null"`
	Unwanted []fktChild `orm:"fk:third_id,constraint:-"`
}

func (fktParent) TableName() string { return "fkt_parents" }

type fktChild struct {
	ID       int64
	ParentID int64
	OtherID  *int64
	ThirdID  int64
	FourthID int64
	Parent   *fktParent `orm:"ondelete:cascade"`
	Other    *fktParent `orm:"ondelete:SET  NULL"`
	Third    *fktParent
	Fourth   *fktParent `orm:"constraint:-"`
}

func (fktChild) TableName() string { return "fkt_children" }

// The two sides of a relation make one constraint, with what each says of it, and either side
// can refuse the one of WithForeignKeys.
func TestForeignKeyOfBothSides(t *testing.T) {
	s, err := SchemaOf[fktChild]()
	if err != nil {
		t.Fatal(err)
	}
	for _, all := range []bool{false, true} {
		fks, err := foreignKeysFor(s, migrateConfig{foreignKeys: all})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, fk := range fks {
			got = append(got, fk.sql(sqlgen.SQLite))
		}
		want := `FOREIGN KEY ("other_id") REFERENCES "fkt_parents" ("id") ON DELETE SET NULL
FOREIGN KEY ("parent_id") REFERENCES "fkt_parents" ("id") ON DELETE CASCADE ON UPDATE CASCADE`
		if strings.Join(got, "\n") != want {
			t.Errorf("WithForeignKeys %v: got\n%s\nwant\n%s", all, strings.Join(got, "\n"), want)
		}
	}
}

type fktClash struct {
	ID    int64
	Items []fktClashItem `orm:"fk:clash_id,ondelete:cascade"`
}

type fktClashItem struct {
	ID      int64
	ClashID int64
	Clash   *fktClash `orm:"ondelete:restrict"`
}

type fktNotNull struct {
	ID       int64
	ParentID int64      `orm:"parent_id,notnull"`
	Parent   *fktParent `orm:"ondelete:set null"`
}

// What a constraint can't do is an error that names the relation.
func TestForeignKeyErrors(t *testing.T) {
	s, err := SchemaOf[fktClashItem]()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foreignKeysFor(s, migrateConfig{}); err == nil || !strings.Contains(err.Error(), "fktClashItem.Clash and fktClash.Items") || !strings.Contains(err.Error(), "ON DELETE RESTRICT and CASCADE") {
		t.Errorf("two actions for one constraint: %v", err)
	}
	if s, err = SchemaOf[fktNotNull](); err != nil {
		t.Fatal(err)
	}
	fks, err := foreignKeysFor(s, migrateConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkForeignKeys(sqlgen.SQLite, s.Table, fks, func(string) bool { return true }); err == nil || !strings.Contains(err.Error(), "fktNotNull.Parent") || !strings.Contains(err.Error(), "NOT NULL") {
		t.Errorf("SET NULL on a NOT NULL column: %v", err)
	}

	type noAction struct {
		ID       int64
		ParentID int64
		Parent   *fktParent `orm:"ondelete:delete"`
	}
	type noSetting struct {
		ID       int64
		ParentID int64
		Parent   *fktParent `gorm:"constraint:OnDelte:CASCADE"`
	}
	type contradiction struct {
		ID       int64
		ParentID int64
		Parent   *fktParent `orm:"constraint:-,ondelete:cascade"`
	}
	type onColumn struct {
		ID       int64
		ParentID int64 `orm:"parent_id,ondelete:cascade"`
	}
	type child struct {
		ID, OwnerID int64
		OwnerType   string
	}
	type poly struct {
		ID       int64
		Children []child `gorm:"polymorphic:Owner;constraint:OnDelete:CASCADE"`
	}
	type polyPlain struct {
		ID       int64
		Children []child `gorm:"polymorphic:Owner;constraint:-"`
	}
	for _, c := range []struct {
		name, want string
		err        error
	}{
		{"unknown action", "ondelete:delete is no foreign key action", schemaErr[noAction]()},
		{"unknown setting", `unknown setting "OnDelte:CASCADE"`, schemaErr[noSetting]()},
		{"action without constraint", "constraint:-", schemaErr[contradiction]()},
		{"on the column", "belongs on the relation field", schemaErr[onColumn]()},
		{"polymorphic", "polymorphic relation can't have a foreign key constraint", schemaErr[poly]()},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) || !strings.HasPrefix(c.err.Error(), "orm: ") {
			t.Errorf("%s: %v, want an error with %q", c.name, c.err, c.want)
		}
	}
	if err := schemaErr[polyPlain](); err != nil {
		t.Error(err)
	}
}

func TestForeignKeyActionString(t *testing.T) {
	for a, want := range map[ForeignKeyAction]string{0: "", ForeignKeyNoAction: "NO ACTION", ForeignKeySetDefault: "SET DEFAULT", 9: "ForeignKeyAction(9)", -1: "ForeignKeyAction(-1)"} {
		if got := a.String(); got != want {
			t.Errorf("%d: %q, want %q", int(a), got, want)
		}
	}
}
