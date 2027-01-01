package sqlgen

import (
	"regexp"
	"strings"

	"liteorm.org/dialect"
)

// NullableType returns sqlType for a column that is to hold NULLs. Where a type of the
// database's own can be NOT NULL by itself, as SQL Server's sysname is, one that isn't known
// to be a type of the server gets a NULL after its name.
func NullableType(d dialect.Dialect, sqlType string) string {
	if n, ok := d.(interface{ nullableType(sqlType string) string }); ok {
		return n.nullableType(sqlType)
	}
	return sqlType
}

// mssqlBareType matches the name of a type with nothing after it: sysname, [dbo].[code].
var mssqlBareType = regexp.MustCompile(`^(\[[^\]]+\]|[^\s()\[\].]+)(\.(\[[^\]]+\]|[^\s()\[\].]+))?$`)

// mssqlOwnTypes are the types of SQL Server whose columns hold a NULL unless told otherwise.
var mssqlOwnTypes = func() map[string]bool {
	types := map[string]bool{}
	for t := range strings.FieldsSeq(`bigint int integer smallint tinyint bit float real decimal dec numeric money smallmoney
		nvarchar varchar nchar char character text ntext varbinary binary image xml json sql_variant hierarchyid geography geometry
		datetime2 datetime smalldatetime date time datetimeoffset uniqueidentifier timestamp rowversion`) {
		types[t] = true
	}
	return types
}()

func (mssqlDialect) nullableType(sqlType string) string {
	if !mssqlBareType.MatchString(sqlType) || mssqlOwnTypes[strings.ToLower(sqlType)] {
		return sqlType
	}
	return sqlType + " NULL"
}
