package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// TestIntrospectedDefaults: a column without a default has none, nullable or not,
// on every backend; and the MySQL family reports the same text for one schema,
// whichever server it is: a constant's value, an expression's SQL.
func TestIntrospectedDefaults(t *testing.T) {
	ctx := context.Background()
	const table = "introspected_defaults"
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, table)
			t.Cleanup(func() { dropTables(t, db, table) })
			ddl := "CREATE TABLE " + table + " (id BIGINT NOT NULL PRIMARY KEY, bare VARCHAR(50), required VARCHAR(50) NOT NULL, word VARCHAR(50) DEFAULT 'x', num INT DEFAULT 5"
			want := map[string]string{} // the exact text, where the backends agree on one
			if db.Dialect().Features().Has(dialect.FeatOnDuplicateKey) {
				// _utf8mb4 0x… is a literal that needs no escapes, whatever sql_mode says.
				ddl += `, empty_text VARCHAR(50) DEFAULT '', null_text VARCHAR(50) DEFAULT 'NULL', quote_text VARCHAR(50) DEFAULT 'it''s ''x'''
					, backslash VARCHAR(50) DEFAULT _utf8mb4 0x615C625C5C6E5C, line_text VARCHAR(50) DEFAULT _utf8mb4 0x6C310A6C320D
					, now_text VARCHAR(50) DEFAULT 'current_timestamp()', accent VARCHAR(50) DEFAULT 'é'
					, price DECIMAL(8,2) DEFAULT 1.5, neg INT DEFAULT -3, bits VARBINARY(4) DEFAULT 0xAB12, day DATE DEFAULT '2020-01-02'
					, at DATETIME DEFAULT CURRENT_TIMESTAMP, at6 DATETIME(6) DEFAULT CURRENT_TIMESTAMP(6), one BIT(1) DEFAULT b'1'`
				want = map[string]string{
					"word": "x", "num": "5", "empty_text": "", "null_text": "NULL", "quote_text": "it's 'x'",
					"backslash": `a\b\\n\`, "line_text": "l1\nl2\r", "now_text": "current_timestamp()", "accent": "é",
					"price": "1.50", "neg": "-3", "bits": "0xAB12", "day": "2020-01-02",
					"at": "CURRENT_TIMESTAMP", "at6": "CURRENT_TIMESTAMP(6)", "one": "b'1'",
				}
			}
			execAll(t, db, ddl+")")

			one, err := orm.IntrospectColumnsFull(ctx, db, table)
			if err != nil {
				t.Fatal(err)
			}
			every, ok, err := orm.IntrospectAllColumnsFull(ctx, db)
			if err != nil || !ok {
				t.Fatalf("IntrospectAllColumnsFull = %v, %v", ok, err)
			}
			for from, cols := range map[string][]orm.ColumnInfo{"IntrospectColumnsFull": one, "IntrospectAllColumnsFull": every[table]} {
				seen := 0
				for _, c := range cols {
					w, exact := want[c.Name]
					switch {
					case c.Name == "id" || c.Name == "bare" || c.Name == "required":
						if c.Default != nil {
							t.Errorf("%s: %s has default %q, want none", from, c.Name, *c.Default)
						}
					case c.Default == nil:
						t.Errorf("%s: %s has no default", from, c.Name)
					case exact && *c.Default != w:
						t.Errorf("%s: %s has default %q, want %q", from, c.Name, *c.Default, w)
					}
					if exact {
						seen++
					}
				}
				if len(cols) < 5 || seen != len(want) {
					t.Errorf("%s: %d columns, %d with a known default; want %d", from, len(cols), seen, len(want))
				}
			}
		})
	}
}
