package sqlgen_test

import (
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestNullableType: only a name that may be a type of the database's own gets a NULL.
func TestNullableType(t *testing.T) {
	for in, want := range map[string]string{
		"sysname": "sysname NULL", "[dbo].[kind of]": "[dbo].[kind of] NULL", "dbo.code": "dbo.code NULL", "[code]": "[code] NULL", "code": "code NULL",
		"UNIQUEIDENTIFIER": "UNIQUEIDENTIFIER", "nvarchar(20)": "nvarchar(20)", "sysname NOT NULL": "sysname NOT NULL", "code default 'a'": "code default 'a'", "xml([dbo].[books])": "xml([dbo].[books])", "": "",
	} {
		if got := sqlgen.NullableType(sqlgen.MSSQL, in); got != want {
			t.Errorf("%q becomes %q, want %q", in, got, want)
		}
	}
	if got := sqlgen.NullableType(sqlgen.Postgres, "citext"); got != "citext" {
		t.Errorf("on Postgres citext becomes %q", got)
	}
}
