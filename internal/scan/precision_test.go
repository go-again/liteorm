package scan

import (
	"reflect"
	"testing"
	"time"

	"liteorm.org/dialect"
)

func TestGormPrecision(t *testing.T) {
	type model struct {
		Both    float64   `gorm:"precision:10;scale:2"`
		Alone   *float32  `gorm:"Precision:4"`
		Time    time.Time `gorm:"precision:3"`
		Scale   float64   `gorm:"scale:2"`
		Zero    float64   `gorm:"precision:0;scale:2"`
		Word    float64   `gorm:"precision:x"`
		Typed   float64   `gorm:"type:money;precision:10"`
		Codec   float64   `gorm:"serializer:json;precision:10"`
		Integer int64     `gorm:"precision:10"`
		Text    string    `gorm:"precision:10"`
		None    float64
	}
	dec := func(pg, others string) *dialect.ColumnTypes {
		return &dialect.ColumnTypes{Postgres: pg, MySQL: others, SQLServer: others}
	}
	want := map[string]*dialect.ColumnTypes{
		"Both":  dec("NUMERIC(10,2)", "DECIMAL(10,2)"),
		"Alone": dec("NUMERIC(4,0)", "DECIMAL(4,0)"),
		"Time":  {Postgres: "TIMESTAMPTZ(3)", MySQL: "DATETIME(3)", SQLServer: "DATETIME2(3)"},
	}
	for sf := range reflect.TypeFor[model]().Fields() {
		if got := GormPrecision(sf, ColumnGoType(sf.Type), false); !reflect.DeepEqual(got, want[sf.Name]) {
			t.Errorf("%s: %+v, want %+v", sf.Name, got, want[sf.Name])
		}
	}
	sf, _ := reflect.TypeFor[model]().FieldByName("Time")
	if got := GormPrecision(sf, "time.Time", true); got == nil || got.Postgres != "TIMESTAMP(3)" {
		t.Errorf("a wall clock: %+v, want TIMESTAMP(3) on Postgres", got)
	}
}
