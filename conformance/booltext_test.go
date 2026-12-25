package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/query"
)

// TestBoolFromOtherColumns: a bool reads the text, number and bit columns that databases
// keep one in, and other text is an error instead of false.
func TestBoolFromOtherColumns(t *testing.T) {
	ctx := context.Background()
	type row struct {
		On bool `orm:"is_on"`
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			one, zero := "CAST(2 AS DECIMAL(5,2))", "CAST(0 AS DECIMAL(5,2))"
			want := map[string]bool{
				"'t'": true, "'T'": true, "'TRUE'": true, "'true'": true, "'1'": true, "'f'": false, "'FALSE'": false, "'0'": false,
				"2": true, "0": false, one: true, zero: false,
			}
			switch b.id {
			case conformance.BackendMySQL, conformance.BackendMariaDB:
				want["b'1'"], want["b'0'"], want["CAST(18446744073709551615 AS UNSIGNED)"] = true, false, true
			case conformance.BackendPostgres:
				want["B'1'"], want["B'0'"], want["CAST(2 AS real)"], want["'\\x01'::bytea"] = true, false, true, true
			case conformance.BackendMSSQL:
				want["CAST(1 AS BIT)"], want["CAST(2 AS real)"] = true, true
			case conformance.BackendSQLite:
				want["x'01'"], want["x'00'"], want["0.5"] = true, false, true
			}
			for expr, on := range want {
				rows, err := query.Raw[row](ctx, b.db, "SELECT "+expr+" AS is_on")
				if err != nil || len(rows) != 1 || rows[0].On != on {
					t.Errorf("%s reads %+v, %v; want %v", expr, rows, err, on)
				}
			}
			for _, text := range []string{"abc", "", "yes"} {
				got, err := query.Raw[bool](ctx, b.db, "SELECT '"+text+"'")
				if err == nil || !strings.Contains(err.Error(), `"`+text+`"`) {
					t.Errorf("%q reads %v, %v; want an error naming it", text, got, err)
				}
			}
		})
	}
}
