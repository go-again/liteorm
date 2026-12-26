package orm

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/scan"
)

// sfClause stands in for clause.Interface; the Field of this package has the name of the
// parameter of the methods below.
type sfClause interface{ Name() string }

// sfDeletedAt stands in for gorm.DeletedAt, which this module doesn't import.
type sfDeletedAt sql.NullTime

func (n *sfDeletedAt) Scan(v any) error               { return (*sql.NullTime)(n).Scan(v) }
func (n sfDeletedAt) Value() (driver.Value, error)    { return sql.NullTime(n).Value() }
func (sfDeletedAt) QueryClauses(*Field) []sfClause    { return nil }
func (sfDeletedAt) DeleteClauses(f *Field) []sfClause { return nil }

// sfUnix is a number that marks a deleted row by the methods of its type.
type sfUnix uint

func (sfUnix) DeleteClauses(*Field) []sfClause { return nil }

// sfTenant adds a condition to each read, and holds a time too.
type sfTenant sql.NullTime

func (*sfTenant) Scan(any) error                 { return nil }
func (sfTenant) Value() (driver.Value, error)    { return nil, nil }
func (*sfTenant) QueryClauses(*Field) []sfClause { return nil }

// sfVersion counts the updates of its row, and refuses one from a stale copy, by the methods
// of its type.
type sfVersion sql.NullInt64

func (v *sfVersion) Scan(x any) error              { return (*sql.NullInt64)(v).Scan(x) }
func (v sfVersion) Value() (driver.Value, error)   { return sql.NullInt64(v).Value() }
func (*sfVersion) CreateClauses(*Field) []sfClause { return nil }
func (*sfVersion) UpdateClauses(*Field) []sfClause { return nil }

// sfStamp changes inserts only.
type sfStamp int64

func (sfStamp) CreateClauses(*Field) []sfClause { return nil }

// sfOther has methods of the same names and other forms.
type sfOther string

func (sfOther) QueryClauses() []string      { return nil }
func (sfOther) DeleteClauses(string) string { return "" }
func (sfOther) UpdateClauses(*Field) string { return "" }
func (sfOther) CreateClauses() []sfClause   { return nil }

type (
	sfAlias   = sfDeletedAt
	sfDefined sfDeletedAt
	sfWrapped struct{ sfDeletedAt }
	SfBase    struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"index"`
	}
)

func TestSoftDeleteByType(t *testing.T) {
	was := scan.GormDeletedAt
	scan.GormDeletedAt = scan.TypeName{PkgPath: reflect.TypeFor[sfDeletedAt]().PkgPath(), Name: "sfDeletedAt"}
	t.Cleanup(func() { scan.GormDeletedAt = was })

	type plain struct {
		ID        int64
		DeletedAt sfDeletedAt
	}
	type pointer struct {
		ID        int64
		DeletedAt *sfDeletedAt
	}
	type alias struct {
		ID        int64
		DeletedAt sfAlias
	}
	type tagged struct {
		ID   int64
		Gone sfDeletedAt `gorm:"column:removed;index"`
	}
	type ormTag struct {
		ID   int64
		Gone sfDeletedAt `orm:"removed"`
	}
	type embedded struct {
		SfBase
		Name string
	}
	type prefixed struct {
		ID   int64
		Base struct{ DeletedAt sfDeletedAt } `gorm:"embedded;embeddedPrefix:b_"`
	}
	type hides struct {
		SfBase
		DeletedAt *time.Time `json:"deleted_at"`
	}
	type hidesSame struct {
		SfBase
		DeletedAt sfDeletedAt `json:"-"`
	}
	type hidesSkipped struct {
		SfBase
		DeletedAt *time.Time `gorm:"-"`
	}
	type notNull struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"not null"`
	}
	type readOnly struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"->"`
	}
	type another struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"softDelete:false"`
		Gone      *time.Time  `orm:"gone,soft_delete"`
	}
	for want, models := range map[string][]any{
		"deleted_at":   {plain{}, pointer{}, alias{}, embedded{}, hides{}, hidesSame{}, hidesSkipped{}, notNull{}, readOnly{}},
		"removed":      {tagged{}, ormTag{}},
		"b_deleted_at": {prefixed{}},
		"gone":         {another{}},
	} {
		for _, m := range models {
			s, err := SchemaOfType(reflect.TypeOf(m))
			if err != nil {
				t.Errorf("%T: %v", m, err)
				continue
			}
			if s.SoftDelete == nil || s.SoftDelete.Column != want || s.SoftDelete.NotNull {
				t.Errorf("%T: soft-delete column %+v, want %s", m, s.SoftDelete, want)
			}
			if !scan.HoldsNullOf(s.Type, want) {
				t.Errorf("%T: %s can't hold NULL", m, want)
			}
		}
	}

	type off struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"softDelete:false"`
	}
	type offORM struct {
		ID        int64
		DeletedAt sfDeletedAt `orm:"deleted_at,soft_delete:false"`
	}
	type skipped struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"-"`
	}
	type hiddenOff struct {
		SfBase
		DeletedAt *time.Time `orm:"deleted_at,soft_delete:false"`
	}
	type unixOff struct {
		ID        int64
		DeletedAt sfUnix `gorm:"softDelete:false"`
	}
	type other struct {
		ID   int64
		Name sfOther
	}
	type nullTime struct {
		ID        int64
		DeletedAt sql.NullTime
	}
	for _, m := range []any{off{}, offORM{}, skipped{}, hiddenOff{}, unixOff{}, other{}, nullTime{}} {
		if s, err := SchemaOfType(reflect.TypeOf(m)); err != nil || s.SoftDelete != nil {
			t.Errorf("%T: %+v, %v; want a model without soft delete", m, s, err)
		}
	}

	type two struct {
		ID   int64
		A, B sfDeletedAt
	}
	type twoWays struct {
		SfBase
		Gone *time.Time `orm:"gone,soft_delete"`
	}
	type twoTags struct {
		ID int64
		A  *time.Time `orm:"a,soft_delete"`
		B  *time.Time `orm:"b,soft_delete"`
	}
	type unix struct {
		ID        int64
		DeletedAt sfUnix
	}
	type unixMilli struct {
		ID        int64
		DeletedAt sfUnix `gorm:"softDelete:milli"`
	}
	type tenant struct {
		ID     int64
		Tenant *sfTenant
	}
	type version struct {
		ID      int64
		Version sfVersion
	}
	type stamp struct {
		ID    int64
		Stamp *sfStamp `gorm:"not null"`
	}
	type versionOff struct {
		ID      int64
		Version sfVersion `gorm:"softDelete:false"`
	}
	type wrapped struct {
		ID        int64
		DeletedAt sfWrapped `gorm:"type:datetime"`
	}
	type zeroValue struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"zeroValue:'1970-01-01 00:00:01'"`
	}
	type hidesText struct {
		SfBase
		DeletedAt string
	}
	type unmigrated struct {
		ID        int64
		DeletedAt sfDeletedAt `gorm:"-:migration"`
	}
	for _, tc := range []struct {
		model any
		want  []string
	}{
		{two{}, []string{"fields A and B", "soft_delete:false"}},
		{twoWays{}, []string{"fields SfBase.DeletedAt and Gone"}},
		{twoTags{}, []string{"fields A and B"}},
		{unix{}, []string{"field DeletedAt", "DeleteClauses", "sfUnix", "soft_delete:false"}},
		{unixMilli{}, []string{"sfUnix", "nullable time"}},
		{tenant{}, []string{"field Tenant", "QueryClauses", "sfTenant"}},
		{version{}, []string{"field Version", "UpdateClauses", "sfVersion", "int64", "soft_delete:false"}},
		{stamp{}, []string{"field Stamp", "CreateClauses", "sfStamp"}},
		{wrapped{}, []string{"DeleteClauses", "sfWrapped"}},
		{zeroValue{}, []string{"DeletedAt", "zeroValue", "NULL"}},
		{hidesText{}, []string{"type string", "hides"}},
		{unmigrated{}, []string{"nomigrate", "soft-delete column"}},
	} {
		_, err := SchemaOfType(reflect.TypeOf(tc.model))
		if err == nil {
			t.Errorf("%T: no error, want one with %q", tc.model, tc.want)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%T: error %q lacks %q", tc.model, err, w)
			}
		}
	}

	if s, err := SchemaOfType(reflect.TypeFor[versionOff]()); err != nil || s.SoftDelete != nil || len(s.Fields) != 2 {
		t.Errorf("an ordinary column of a type with gorm's methods: %+v, %v", s, err)
	}

	type defined struct {
		ID        int64
		DeletedAt sfDefined
	}
	if s, err := SchemaOfType(reflect.TypeFor[defined]()); err == nil && s.SoftDelete != nil {
		t.Error("a type defined over the soft-delete type, without its methods, is a soft delete")
	}
}
