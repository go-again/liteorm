package sqlgen

import (
	"testing"

	"liteorm.org/internal/goclass"
)

// TestTypeTablesComplete: every dialect's type table names a column type for
// every storage class, apart from text on a dialect that sizes it.
func TestTypeTablesComplete(t *testing.T) {
	for name, tt := range map[string]typeTable{
		"sqlite": sqliteTypes, "postgres": postgresTypes, "mysql": mysqlTypes, "mssql": mssqlTypes,
	} {
		for c := range goclass.Count {
			if c == goclass.Text && tt.sizedText != "" {
				if tt.classes[c] != "" {
					t.Errorf("%s: text has both a fixed type and a sized type", name)
				}
				continue
			}
			if tt.classes[c] == "" {
				t.Errorf("%s: no column type for class %d", name, c)
			}
		}
	}
}
