package gen

import (
	"regexp"
	"strconv"
	"strings"
)

// TypePolicy selects how [SQLToGo] maps a SQL type name to a Go type.
type TypePolicy uint8

const (
	// CoarseTypes maps a name the same way whichever backend reported it, for a
	// live database's column types ([FromDB]). Every integer width is int64 and
	// every float is float64. The name is matched word by word after any (…)
	// length, precision or modifier list is dropped, so varchar(255), tinyint(1)
	// and int unsigned keep their base type, while interval, point, int4range
	// and other names that merely contain a known word do not match. Arrays, by
	// a [] suffix, an ARRAY word or a leading underscore (a Postgres element
	// udt_name such as _int4), and every name it does not know map to string.
	CoarseTypes TypePolicy = iota
	// PreciseTypes keeps the width the name states, for the type names of a
	// parsed schema (the sqlc plugin): smallint is int16, integer int32, real
	// float32. The whole name must match, apart from a trailing length,
	// precision or scale in parentheses (varchar(255), numeric(10,2)), and a
	// name it does not know maps to any. A float's precision picks its width:
	// float(24) is float32, float(53) float64.
	PreciseTypes
)

// String returns the policy's token: "coarse" or "precise".
func (p TypePolicy) String() string {
	switch p {
	case CoarseTypes:
		return "coarse"
	case PreciseTypes:
		return "precise"
	}
	return "TypePolicy(" + strconv.Itoa(int(p)) + ")"
}

// SQLToGo returns the Go type for a SQL type name, matched case-insensitively
// under policy p. Under both policies the exact decimals numeric, decimal and
// money map to string, since a float64 would round them; re-type the generated
// field to use a decimal type. MySQL reports its bool as tinyint, which maps to
// an integer.
func SQLToGo(sqlType string, p TypePolicy) string {
	if p == PreciseTypes {
		if t := preciseGoType(strings.ToLower(strings.TrimSpace(sqlType))); t != "" {
			return t
		}
		return "any"
	}
	return coarseGoTypes[coarseClass(sqlType)]
}

// preciseGoType returns the Go type of a lower-case SQL type name under
// PreciseTypes, or "" for none. The name must be in the table, apart from a
// trailing length, precision or scale in parentheses (varchar(255),
// numeric(10,2)), which does not change the Go type, except that a float's
// precision picks float32 up to 24 bits and float64 above.
func preciseGoType(name string) string {
	if t := lookupType(name).precise; t != "" {
		return t
	}
	base, mod, ok := strings.Cut(name, "(")
	mod, closed := strings.CutSuffix(mod, ")")
	if !ok || !closed || strings.ContainsAny(mod, "()") {
		return ""
	}
	base = strings.TrimSpace(base)
	if base == "float" {
		bits, err := strconv.Atoi(strings.TrimSpace(mod))
		switch {
		case err != nil:
			return ""
		case bits <= 24:
			return "float32"
		}
		return "float64"
	}
	return lookupType(base).precise
}

// lookupType returns the table entry for a lower-case SQL type name, also when
// the name comes with its spaces removed ("doubleprecision"), the way sqlc's
// SQLite engine sends a multi-word type.
func lookupType(name string) sqlType {
	if t, ok := sqlTypes[name]; ok {
		return t
	}
	return squashedTypes[name]
}

// squashedTypes maps each multi-word name in sqlTypes, with its spaces removed,
// to its entry.
var squashedTypes = func() map[string]sqlType {
	m := map[string]sqlType{}
	for name, t := range sqlTypes {
		if strings.Contains(name, " ") {
			m[strings.ReplaceAll(name, " ", "")] = t
		}
	}
	return m
}()

// typeClass groups the SQL types that CoarseTypes maps to one Go type. When the
// words of a name belong to several classes ("unsigned big int", "varchar
// binary"), the smallest one other than classOther decides.
type typeClass uint8

const (
	classOther typeClass = iota
	classInt
	classBool
	classFloat
	classDecimal
	classText
	classBytes
	classTime
)

// coarseGoTypes is the Go type of each class under CoarseTypes.
var coarseGoTypes = [...]string{
	classOther:   "string",
	classInt:     "int64",
	classBool:    "bool",
	classFloat:   "float64",
	classDecimal: "string",
	classText:    "string",
	classBytes:   "[]byte",
	classTime:    "time.Time",
}

// sqlType is what is known of one SQL type name.
type sqlType struct {
	class   typeClass // its class for CoarseTypes
	precise string    // its Go type under PreciseTypes, "" for any
}

// sqlTypes maps lower-case SQL type names, in Postgres, MySQL, SQLite and SQL
// Server spellings, to their types.
var sqlTypes = map[string]sqlType{
	"tinyint":     {classInt, "int16"},
	"smallint":    {classInt, "int16"},
	"int2":        {classInt, "int16"},
	"smallserial": {classInt, "int16"},
	"serial2":     {classInt, "int16"},
	"year":        {classOther, "int16"},
	"mediumint":   {classInt, "int32"},
	"integer":     {classInt, "int32"},
	"int":         {classInt, "int32"},
	"int4":        {classInt, "int32"},
	"serial":      {classInt, "int32"},
	"serial4":     {classInt, "int32"},
	"bigint":      {classInt, "int64"},
	"int8":        {classInt, "int64"},
	"bigserial":   {classInt, "int64"},
	"serial8":     {classInt, "int64"},
	"int1":        {classInt, ""},
	"int3":        {classInt, ""},
	"middleint":   {classInt, ""},

	"boolean": {classBool, "bool"},
	"bool":    {classBool, "bool"},
	"bit":     {classBool, ""},

	"real":             {classFloat, "float32"},
	"float4":           {classFloat, "float32"},
	"float":            {classFloat, "float32"},
	"double precision": {classFloat, "float64"},
	"double":           {classFloat, "float64"},
	"float8":           {classFloat, "float64"},

	"numeric": {classDecimal, "string"},
	"decimal": {classDecimal, "string"},
	"money":   {classDecimal, "string"},

	"text":              {classText, "string"},
	"tinytext":          {classText, "string"},
	"mediumtext":        {classText, "string"},
	"longtext":          {classText, "string"},
	"citext":            {classText, "string"},
	"char":              {classText, "string"},
	"varchar":           {classText, "string"},
	"bpchar":            {classText, "string"},
	"character":         {classText, "string"},
	"character varying": {classText, "string"},
	"uuid":              {classText, "string"},
	"name":              {classOther, "string"},
	"enum":              {classOther, "string"},
	"bit varying":       {classOther, ""}, // unlike bit, a bit string

	"bytea":      {classBytes, "[]byte"},
	"binary":     {classBytes, "[]byte"},
	"varbinary":  {classBytes, "[]byte"},
	"blob":       {classBytes, "[]byte"},
	"tinyblob":   {classBytes, "[]byte"},
	"mediumblob": {classBytes, "[]byte"},
	"longblob":   {classBytes, "[]byte"},
	"json":       {classOther, "[]byte"},
	"jsonb":      {classOther, "[]byte"},

	"date":                        {classTime, "time.Time"},
	"time":                        {classTime, "time.Time"},
	"timetz":                      {classOther, "string"}, // the offset of no date
	"time with time zone":         {classOther, "string"},
	"timestamp":                   {classTime, "time.Time"},
	"timestamptz":                 {classTime, "time.Time"},
	"timestamp with time zone":    {classTime, "time.Time"},
	"timestamp without time zone": {classTime, "time.Time"},
	"datetime":                    {classTime, "time.Time"},
	"datetime2":                   {classTime, ""},
	"smalldatetime":               {classTime, ""},
	"datetimeoffset":              {classTime, ""},
}

// parenGroup matches a (…) length, precision or modifier list in a type name.
var parenGroup = regexp.MustCompile(`\([^)]*\)`)

// coarseClass returns the class of a SQL type name: that of the whole name when
// the table has it, else the deciding class among its words.
func coarseClass(name string) typeClass {
	name = strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(name, "[") || strings.HasPrefix(name, "_") {
		return classOther
	}
	words := strings.Fields(parenGroup.ReplaceAllString(name, " "))
	if t, ok := sqlTypes[strings.Join(words, " ")]; ok {
		return t.class
	}
	if t, ok := squashedTypes[strings.Join(words, "")]; ok {
		return t.class
	}
	best := classOther
	for _, w := range words {
		if w == "array" {
			return classOther
		}
		if c := wordClass(w); c != classOther && (best == classOther || c < best) {
			best = c
		}
	}
	return best
}

// wordClass returns the class of one word of a type name. A character, text or
// binary type not in the table is known by its ending: nvarchar, ntext, nclob,
// varbinary, longblob.
func wordClass(w string) typeClass {
	if t, ok := sqlTypes[w]; ok {
		return t.class
	}
	switch {
	case strings.HasSuffix(w, "char"), strings.HasSuffix(w, "text"), strings.HasSuffix(w, "clob"):
		return classText
	case strings.HasSuffix(w, "blob"), strings.HasSuffix(w, "binary"):
		return classBytes
	}
	return classOther
}
