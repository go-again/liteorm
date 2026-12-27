package orm

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type dupBase struct {
	Name string
}

// dupEmbeds promotes a Name from two embedded structs at one depth.
type dupEmbeds struct {
	ID int64
	dupBase
	dupPrefixInner
}

// dupNamed has a Name of its own beside that of a named embed, which Go doesn't hide.
type dupNamed struct {
	ID   int64
	Name string
	Base dupBase `orm:"embedded"`
}

// dupExplicit names one column twice through explicit tags.
type dupExplicit struct {
	ID    int64
	Title string `orm:"title"`
	Head  string `orm:"title"`
}

type dupPrefixInner struct {
	Name string
}

// dupPrefix embeds with a prefix that lands on a column it already has.
type dupPrefix struct {
	ID       int64
	AName    string         `orm:"a_name"`
	Embedded dupPrefixInner `orm:"embedded,prefix:a_"`
}

// dupCase differs from an existing column only in letter case.
type dupCase struct {
	ID    int64
	Email string `orm:"email"`
	Mail  string `orm:"EMAIL"`
}

// Two fields that resolve to one column are a schema error naming both fields,
// reported at schema resolution rather than by the database.
func TestDuplicateColumnIsSchemaError(t *testing.T) {
	cases := []struct {
		name string
		err  func() error
		want []string
	}{
		{"two embeds", func() error { _, err := SchemaOf[dupEmbeds](); return err }, []string{`"name"`, "dupBase.Name", "dupPrefixInner.Name"}},
		{"named embed", func() error { _, err := SchemaOf[dupNamed](); return err }, []string{`"name"`, "Base.Name"}},
		{"explicit tags", func() error { _, err := SchemaOf[dupExplicit](); return err }, []string{`"title"`, "Title", "Head"}},
		{"embed prefix", func() error { _, err := SchemaOf[dupPrefix](); return err }, []string{`"a_name"`, "AName", "Name"}},
		{"letter case", func() error { _, err := SchemaOf[dupCase](); return err }, []string{"Email", "Mail"}},
	}
	for _, c := range cases {
		err := c.err()
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if !strings.HasPrefix(err.Error(), "orm: ") {
			t.Errorf("%s: error %q lacks the orm prefix", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q does not name %s", c.name, err, w)
			}
		}
	}
}

// lateCodecs counts the codecs TestSchemaErrorIsNotCached has registered. Both
// the codec registry and the schema cache last for the process, so each run of
// the test needs a codec name and a model type no earlier run used.
var lateCodecs int

// A schema that fails because a codec is not registered yet is not cached: once
// the codec is registered, the next resolution succeeds and types the column by
// the codec's storage.
func TestSchemaErrorIsNotCached(t *testing.T) {
	lateCodecs++
	name := fmt.Sprintf("schemacheck-late-%d", lateCodecs)
	model := reflect.StructOf([]reflect.StructField{
		{Name: "ID", Type: reflect.TypeFor[int64]()},
		{Name: "Tags", Type: reflect.TypeFor[[]string](), Tag: reflect.StructTag(`orm:"tags,codec:` + name + `"`)},
	})
	if _, err := SchemaOfType(model); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("before registration: err = %v, want a not-registered error", err)
	}
	jsonCodec, _ := codec.Get("json")
	codec.Register(name, jsonCodec)
	s, err := SchemaOfType(model)
	if err != nil {
		t.Fatalf("after registration: %v", err)
	}
	if got := s.fieldByColumn("tags").dialField.GoType; got != "string" {
		t.Errorf("tags column Go type = %q, want the codec's text storage %q", got, "string")
	}
}

type rnCountry struct {
	ID   int64
	Name string
}

type rnAddress struct {
	CountryID int64
	Country   *rnCountry
}

type rnPlainAddress struct {
	CountryID int64
	Country   *rnCountry `orm:"-"`
}

type rnTwoAddresses struct {
	ID       int64
	Postal   rnAddress `orm:"embedded,embeddedprefix:postal_"`
	Visiting rnAddress `orm:"embedded,embeddedprefix:visiting_"`
}

type rnBeside struct {
	ID        int64
	CountryID int64
	Country   *rnCountry
	Postal    rnAddress `orm:"embedded,embeddedprefix:postal_"`
}

type rnPromoted struct {
	ID        int64
	rnAddress `orm:"embeddedprefix:own_"`
	Postal    rnAddress `orm:"embedded,embeddedprefix:postal_"`
}

type rnRenamed struct {
	ID              int64
	Postal          rnPlainAddress `orm:"embedded,embeddedprefix:postal_"`
	Visiting        rnPlainAddress `orm:"embedded,embeddedprefix:visiting_"`
	PostalCountry   *rnCountry     `orm:"fk:postal_country_id"`
	VisitingCountry *rnCountry     `orm:"fk:visiting_country_id"`
}

// A relation is found by its field name, which is that of the field Go gives the name to,
// or of the least nested one; two that are equally near are an error naming both.
func TestRelationsOfOneName(t *testing.T) {
	for _, tc := range []struct {
		typ      reflect.Type
		relation string
		key, err string
	}{
		{reflect.TypeFor[rnTwoAddresses](), "Country", "", "relations Postal.Country and Visiting.Country have one name"},
		{reflect.TypeFor[rnBeside](), "Country", "country_id", ""},
		{reflect.TypeFor[rnPromoted](), "Country", "own_country_id", ""},
		{reflect.TypeFor[rnRenamed](), "PostalCountry", "postal_country_id", ""},
		{reflect.TypeFor[rnRenamed](), "VisitingCountry", "visiting_country_id", ""},
	} {
		s, err := SchemaOfType(tc.typ)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %v; want an error with %q", tc.typ.Name(), err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.typ.Name(), err)
		} else if got := s.Relations[tc.relation].OwnerKey; got != tc.key {
			t.Errorf("%s.%s joins on %q, want %q", tc.typ.Name(), tc.relation, got, tc.key)
		}
	}
}

type gkBoth struct {
	A int64 `orm:"a,pk,autoincrement"`
	B int64 `gorm:"primaryKey;autoIncrement"`
}

type gkSecond struct {
	TenantID int64 `orm:"tenant_id,pk"`
	ID       int64 `orm:"id,pk,auto"`
}

type gkFirst struct {
	ID       int64 `orm:"id,pk,autoincrement"`
	TenantID int64 `orm:"tenant_id,pk"`
}

type gkBeside struct {
	Code string `orm:"code,pk,size:20"`
	No   int64  `orm:"no,autoincrement"`
}

// The table of a model has the database generate every autoincrement column where that can,
// and an index of its own where such a column has to lead one.
func TestGeneratedColumnsTable(t *testing.T) {
	for _, tc := range []struct {
		typ  reflect.Type
		d    dialect.Dialect
		want string
	}{
		{reflect.TypeFor[gkSecond](), sqlgen.SQLite, `"tenant_id" INTEGER NOT NULL, "id" INTEGER NOT NULL, PRIMARY KEY ("tenant_id", "id")`},
		{reflect.TypeFor[gkSecond](), sqlgen.Postgres, `"tenant_id" BIGINT NOT NULL, "id" BIGSERIAL NOT NULL, PRIMARY KEY ("tenant_id", "id")`},
		{reflect.TypeFor[gkSecond](), sqlgen.MySQL, "`tenant_id` BIGINT NOT NULL, `id` BIGINT AUTO_INCREMENT NOT NULL, PRIMARY KEY (`tenant_id`, `id`), INDEX (`id`)"},
		{reflect.TypeFor[gkFirst](), sqlgen.MySQL, "`id` BIGINT AUTO_INCREMENT NOT NULL, `tenant_id` BIGINT NOT NULL, PRIMARY KEY (`id`, `tenant_id`)"},
		{reflect.TypeFor[gkBoth](), sqlgen.Postgres, `"a" BIGSERIAL NOT NULL, "b" BIGSERIAL NOT NULL, PRIMARY KEY ("a", "b")`},
		{reflect.TypeFor[gkBeside](), sqlgen.SQLite, `"code" TEXT PRIMARY KEY NOT NULL, "no" INTEGER`},
		{reflect.TypeFor[gkBeside](), sqlgen.MySQL, "`code` VARCHAR(20) PRIMARY KEY, `no` BIGINT AUTO_INCREMENT, INDEX (`no`)"},
		{reflect.TypeFor[gkBeside](), sqlgen.MSSQL, `[code] NVARCHAR(20) PRIMARY KEY, [no] BIGINT IDENTITY(1,1)`},
		{reflect.TypeFor[gkSecond](), sqlgen.MSSQL, `[tenant_id] BIGINT NOT NULL, [id] BIGINT IDENTITY(1,1) NOT NULL, PRIMARY KEY ([tenant_id], [id])`},
	} {
		s, err := SchemaOfType(tc.typ)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(strings.Fields(createTableSQL(s, tc.d, nil)), " ")
		if !strings.HasSuffix(got, "( "+tc.want+" )") {
			t.Errorf("%s on %s:\n%s\nwant\n%s", tc.typ.Name(), tc.d.Name(), got, tc.want)
		}
	}
}
