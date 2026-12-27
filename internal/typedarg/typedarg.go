// Package typedarg marks a bind argument with what the core knows about its place
// in a statement, for a backend whose driver has to be told more than the
// argument's Go type to bind it right: the kind of column it goes to, a [Kind],
// and whether the statement stores it or compares it, a [Role]. The backend knows
// the driver type, so a mark names none.
package typedarg

import (
	"database/sql"
	"database/sql/driver"
	"slices"
	"strconv"
	"time"
)

// Kind is what the type of a column asks of the values bound to it.
type Kind uint8

const (
	// None is a column whose values bind by their Go type alone.
	None Kind = iota
	// DateTime is a column that stores a time coarser than the driver binds one
	// (DATETIME, SMALLDATETIME), so a time must reach it in the column's own
	// precision to compare equal to the value stored.
	DateTime
	// VarChar is a text column of single-byte characters (CHAR, VARCHAR, TEXT).
	VarChar
	// Date is a column that stores a calendar date and no time of day (DATE).
	Date
	// TimeOfDay is a column that stores a time of day and no date (TIME).
	TimeOfDay
	// Instant is a column that stores a time with its offset from UTC
	// (DATETIMEOFFSET).
	Instant
	// Binary is a column of bytes (BINARY, VARBINARY), which a server may refuse a
	// NULL of another type for.
	Binary
	// NVarChar is a text column of two-byte characters (NCHAR, NVARCHAR, NTEXT), in
	// which a server takes bytes for characters as they are, whatever they encode.
	NVarChar
	// Unsigned is a column of 64-bit integers without a sign (BIGINT UNSIGNED), which
	// holds the numbers above math.MaxInt64 that no other integer column does.
	Unsigned
	// Bits is a column of more bits than one (BIT(12)), which a driver may read as bytes
	// that the server then compares with the column as text.
	Bits
	// Single is a column of single-precision numbers (FLOAT) that the server compares with
	// a double as it is, so 0.1 isn't the 0.1 that the column holds.
	Single
	// JSON is a column of a JSON type that the server compares with a text as with a JSON
	// string, so a condition has to say that the text is JSON.
	JSON
)

// String returns the kind's token, such as "none", "datetime" or "varchar".
func (k Kind) String() string {
	switch k {
	case None:
		return "none"
	case DateTime:
		return "datetime"
	case VarChar:
		return "varchar"
	case Date:
		return "date"
	case TimeOfDay:
		return "time"
	case Instant:
		return "instant"
	case Binary:
		return "binary"
	case NVarChar:
		return "nvarchar"
	case Unsigned:
		return "unsigned"
	case Bits:
		return "bits"
	case Single:
		return "single"
	case JSON:
		return "json"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Role is what a statement does with an argument.
type Role uint8

const (
	// Unknown is the role of an argument of SQL the builders did not write, or of
	// one no builder has placed yet.
	Unknown Role = iota
	// Compared is an argument the statement reads: one of a condition, a join, a
	// select list or a derived table.
	Compared
	// Written is an argument the statement stores in a column: an inserted value or
	// one of an assignment.
	Written
)

// String returns "unknown", "compared" or "written".
func (r Role) String() string {
	switch r {
	case Unknown:
		return "unknown"
	case Compared:
		return "compared"
	case Written:
		return "written"
	}
	return "Role(" + strconv.Itoa(int(r)) + ")"
}

// Typer is implemented by a dialect whose backend binds an argument by the
// column it goes to and by its role. The arguments of a dialect that is not a
// Typer are never marked.
type Typer interface {
	// ArgKind returns the kind of a column declared with sqlType, a column type
	// as written in a model's tag or reported by the catalog. A column whose type
	// isn't declared is Binary when it stores bytes, NVarChar when it stores text that a
	// program may hand over as bytes, and None otherwise.
	ArgKind(sqlType string) Kind
}

// DeclaredTyper is implemented by a dialect whose backend, which need not be one of a Typer,
// binds the values for some column types in another way than by their Go type alone. Only a
// declared type has such a kind.
type DeclaredTyper interface {
	// DeclaredKind returns Unsigned, Bits, Single, Date or JSON for a column declared with
	// sqlType, a column type as written in a model's tag or reported by the catalog, or
	// None for a type that is none of these.
	DeclaredKind(sqlType string) Kind
}

// Arg is an argument with its marks. As a driver.Valuer it yields the value
// itself, so a backend that does not look for marks binds the argument as if it
// had none.
type Arg struct {
	Kind Kind
	Role Role
	// V is the argument. With a Kind it is a time.Time, a string for VarChar or a
	// uint64 for Unsigned; without one it is whatever the caller passed.
	V any
	// WallClock says that the column stores V, a time.Time, as the date and time
	// of day V shows (see MarkWallClock), whatever zone the backend keeps other
	// times in.
	WallClock bool
}

// Value returns the argument without its marks.
func (a Arg) Value() (driver.Value, error) {
	return driver.DefaultParameterConverter.ConvertValue(a.V)
}

// Mark returns v marked with k. A value the kind says nothing about is returned
// as it is: one whose Value method fails, and one that does not bind as a string
// (VarChar), a number above math.MaxInt64 (Unsigned), up to eight bytes (Bits) or a time
// (the other kinds). So is a NULL, but that of a Binary column becomes a nil []byte, which
// needs no mark: a NULL of the column's own type. Nor do the bytes for an NVarChar column,
// which become the string they are the text of. The bytes for a Bits column become the
// number they are, marked Unsigned, and a float for a Single one the closest number that it
// holds, without a mark.
func Mark(k Kind, v any) any {
	if k == None {
		return v
	}
	if b, ok := v.([]byte); ok && k == Binary {
		return b
	}
	switch k {
	case Unsigned:
		return markUnsigned(v)
	case Bits:
		return markBits(v)
	case Single:
		return single(v)
	case JSON:
		return v // it is the condition that differs
	}
	dv, err := driver.DefaultParameterConverter.ConvertValue(v)
	if err != nil {
		return v
	}
	ok := false
	switch k {
	case DateTime, Date, TimeOfDay, Instant:
		_, ok = dv.(time.Time)
	case VarChar:
		_, ok = dv.(string)
	case Binary:
		if b, isBytes := dv.([]byte); isBytes || dv == nil {
			return b
		}
	case NVarChar:
		if b, isBytes := dv.([]byte); isBytes && b != nil {
			return string(b)
		}
	}
	if !ok {
		return v
	}
	return Arg{Kind: k, V: dv}
}

// Place gives each of args the role r, in place: a marked argument keeps its
// kind, and one inside a sql.NamedArg is marked there. A value of a basic type
// other than time.Time is left as it is, since its role changes nothing. Any
// other type may bind as a time through its Value method, which is not called to
// find out.
func Place(args []any, r Role) {
	for i, a := range args {
		args[i] = place(a, r)
	}
}

func place(a any, r Role) any {
	switch v := a.(type) {
	case nil, bool, string, []byte,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return a
	case Arg:
		v.Role = r
		return v
	case sql.NamedArg:
		v.Value = place(v.Value, r)
		return v
	}
	return Arg{Role: r, V: a}
}

// Plain returns args without their marks. It returns args itself when none is
// marked, and never modifies it.
func Plain(args []any) []any {
	var out []any
	for i, a := range args {
		v, marked := plain(a)
		if !marked {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = v
	}
	if out == nil {
		return args
	}
	return out
}

// plain returns a without its marks, and whether it had any.
func plain(a any) (any, bool) {
	switch v := a.(type) {
	case Arg:
		return v.V, true
	case sql.NamedArg:
		inner, marked := plain(v.Value)
		v.Value = inner
		return v, marked
	}
	return a, false
}
