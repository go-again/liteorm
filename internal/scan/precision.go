package scan

import (
	"fmt"
	"reflect"
	"strconv"

	"liteorm.org/dialect"
)

// GormPrecision returns the column types that the precision: and scale: of sf's gorm tag
// stand for, for a column that holds a goType, a canonical Go type name: a decimal for a
// float, and a time with that many digits of a second, as gorm makes them. It is nil when
// the tag has neither, a type: or a codec, when it is an orm tag, whose type: says it, and
// for any other goType, which gorm ignores them for. SQLite has no such types, and a wall
// clock (noZone) none with a zone.
func GormPrecision(sf reflect.StructField, goType string, noZone bool) *dialect.ColumnTypes {
	opts := schemaOptions(sf)
	if opts.kind != TagGorm || opts.value(OptType) != "" || opts.value(OptCodec) != "" {
		return nil
	}
	// gorm takes a value that isn't a number for 0, and that for none.
	p, _ := strconv.Atoi(opts.value(optPrecision))
	if p <= 0 {
		return nil
	}
	switch goType {
	case "float32", "float64":
		s, _ := strconv.Atoi(opts.value(optScale))
		t := fmt.Sprintf("DECIMAL(%d,%d)", p, max(s, 0))
		return &dialect.ColumnTypes{Postgres: "NUMERIC" + t[len("DECIMAL"):], MySQL: t, SQLServer: t}
	case "time.Time":
		digits := "(" + strconv.Itoa(p) + ")"
		pg := "TIMESTAMPTZ"
		if noZone {
			pg = "TIMESTAMP"
		}
		return &dialect.ColumnTypes{Postgres: pg + digits, MySQL: "DATETIME" + digits, SQLServer: "DATETIME2" + digits}
	}
	return nil
}

// ChosenColumnType returns the one of types that is for d, and "" when types is nil or d
// isn't one of LiteORM's dialects.
func ChosenColumnType(d dialect.Dialect, types *dialect.ColumnTypes) string {
	c, ok := d.(columnTypeChooser)
	if types == nil || !ok {
		return ""
	}
	return c.ChooseColumnType(*types)
}
