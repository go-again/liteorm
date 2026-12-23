package mssql

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/internal/typedarg"
)

// bindDeclared gives each argument marked with the declared type of its column
// the driver type of that column, and returns the others as they are. It returns
// args itself when none is marked, and never modifies it.
func bindDeclared(args []any) []any {
	var out []any
	for i, a := range args {
		m, ok := a.(typedarg.Arg)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = driverArg(m)
	}
	if out == nil {
		return args
	}
	return out
}

// driverArg returns what the driver gets for a marked argument: a DATETIME for a
// time bound to a DATETIME or SMALLDATETIME column, and a VARCHAR for a string
// bound to a CHAR, VARCHAR or TEXT one. A value the narrower parameter could not
// carry unchanged stays as the driver binds it by default, and the server
// converts it or refuses it: the driver moves a time outside DATETIME's years to
// the nearest one inside, and sends a VARCHAR's bytes as they are, so a string
// beyond ASCII would be read in the code page of the database.
func driverArg(m typedarg.Arg) any {
	switch v := m.V.(type) {
	case time.Time:
		if m.Kind == typedarg.DateTime && v.Year() >= minDateTimeYear && v.Year() <= maxDateTimeYear {
			return mssqldriver.DateTime1(v)
		}
	case string:
		if m.Kind == typedarg.VarChar && isASCII(v) {
			return mssqldriver.VarChar(v)
		}
	}
	return m.V
}

// The years a DATETIME holds.
const (
	minDateTimeYear = 1753
	maxDateTimeYear = 9999
)

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}
