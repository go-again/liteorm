package orm

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"liteorm.org/internal/scan"
)

type stampBase struct{ CreatedAt time.Time }

type stampNames struct {
	stampBase
	ID        int64
	UpdatedAt time.Time
	Made      *int64 `gorm:"autoCreateTime:nano"`
	Both      int64  `orm:"both,autocreatetime,autoupdatetime"`
	Off       int64  `orm:"off,autocreatetime:false"`
}

type stampOptOut struct {
	ID        int64
	CreatedAt time.Time `gorm:"autoCreateTime:false"`
}

type stampText struct {
	ID        int64
	CreatedAt string
}

// TestCreateTimeColumns: the columns an upsert keeps are the ones the schema stamps on
// create only, by an option or by the name of the field, under either naming.
func TestCreateTimeColumns(t *testing.T) {
	defer UseNamingStrategy(scan.ActiveNaming())
	for _, naming := range []NamingStrategy{NativeNaming, GormNaming} {
		UseNamingStrategy(naming)
		want := map[reflect.Type][]string{
			reflect.TypeFor[stampNames]():  {"made"},
			reflect.TypeFor[stampOptOut](): {},
			reflect.TypeFor[stampText]():   {},
		}
		if naming == GormNaming {
			want[reflect.TypeFor[stampNames]()] = []string{"created_at", "made"}
		}
		for typ, cols := range want {
			if got := scan.CreateTimeColumnsOf(typ); !slices.Equal(got, cols) {
				t.Errorf("%v, %s: %v, want %v", naming, typ, got, cols)
			}
			s, err := SchemaOfType(typ)
			if err != nil {
				t.Fatal(err)
			}
			schema := []string{}
			for _, f := range s.Fields {
				if f.AutoCreate && !f.AutoUpdate {
					schema = append(schema, f.Column)
				}
			}
			if !slices.Equal(schema, cols) {
				t.Errorf("%v, %s: the schema stamps %v on create only, want %v", naming, typ, schema, cols)
			}
		}
	}
}
