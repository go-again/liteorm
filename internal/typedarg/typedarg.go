// Package typedarg marks a bind argument with the kind of column it goes to,
// for a backend whose driver has to be told more than the argument's Go type to
// bind it the way the column stores it. The core knows the column and the
// backend knows the driver type, so a mark names neither: it is a [Kind].
package typedarg

import (
	"database/sql/driver"
	"slices"
	"strconv"
	"time"
)

// Kind is what the declared type of a column asks of the values bound to it.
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
)

// String returns the kind's token: "none", "datetime" or "varchar".
func (k Kind) String() string {
	switch k {
	case None:
		return "none"
	case DateTime:
		return "datetime"
	case VarChar:
		return "varchar"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Typer is implemented by a dialect whose backend binds an argument by the
// column it goes to. The arguments of a dialect that is not a Typer are never
// marked.
type Typer interface {
	// ArgKind returns the kind of a column declared with sqlType, a column type
	// as written in a model's tag or reported by the catalog.
	ArgKind(sqlType string) Kind
}

// Arg is an argument marked with the kind of its column. As a driver.Valuer it
// yields the value itself, so a backend that does not look for marks binds the
// argument as if it had none.
type Arg struct {
	Kind Kind
	V    driver.Value // a time.Time for DateTime, a string for VarChar
	// WallClock says that the column stores V, a time.Time, as the date and time
	// of day V shows (see MarkWallClock), whatever zone the backend keeps other
	// times in.
	WallClock bool
}

// Value returns the argument without its mark.
func (a Arg) Value() (driver.Value, error) { return a.V, nil }

// Mark returns v marked with k. A value the kind says nothing about is returned
// as it is: a NULL, one whose Value method fails, and one that does not bind as
// a time (DateTime) or a string (VarChar).
func Mark(k Kind, v any) any {
	if k == None {
		return v
	}
	dv, err := driver.DefaultParameterConverter.ConvertValue(v)
	if err != nil {
		return v
	}
	ok := false
	switch k {
	case DateTime:
		_, ok = dv.(time.Time)
	case VarChar:
		_, ok = dv.(string)
	}
	if !ok {
		return v
	}
	return Arg{Kind: k, V: dv}
}

// Plain returns args without their marks. It returns args itself when none is
// marked, and never modifies it.
func Plain(args []any) []any {
	var out []any
	for i, a := range args {
		m, ok := a.(Arg)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = m.V
	}
	if out == nil {
		return args
	}
	return out
}
