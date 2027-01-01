package conformance_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"liteorm.org/gen"
)

// TestMSSQLGeneratedModelDeclaresTypes: the model generated from a table
// declares the types of its columns, with their lengths, but for those that
// its Go types give.
func TestMSSQLGeneratedModelDeclaresTypes(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS gen_types",
		"CREATE TABLE gen_types (code VARCHAR(20) NOT NULL PRIMARY KEY, at DATETIME NOT NULL, small SMALLDATETIME NULL, fixed CHAR(6) NOT NULL, body VARCHAR(MAX) NULL, [unique] VARCHAR(5) NOT NULL, at2 DATETIME2 NOT NULL, day DATE NOT NULL, clock TIME(3) NULL, sent DATETIMEOFFSET NOT NULL, wide NVARCHAR(20) NOT NULL, old TEXT NULL, n INT NOT NULL)")
	t.Cleanup(func() { _, _ = db.Exec(ctx, "DROP TABLE IF EXISTS gen_types") })
	models, err := gen.FromDB(ctx, db, "gen_types")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := gen.WriteModels(&buf, "models", models...); err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(buf.String()), " ")
	for _, want := range []string{
		"Code string `orm:\"code,pk,type:varchar(20)\"`", "At time.Time `orm:\"at,type:datetime,notnull\"`", "Small *time.Time `orm:\"small,type:smalldatetime\"`",
		"Fixed string `orm:\"fixed,type:char(6),notnull\"`", "Body *string `orm:\"body,type:varchar(max)\"`", "Unique string `orm:\"column:unique,type:varchar(5),notnull\"`",
		"At2 time.Time `orm:\"at2,notnull\"`", "Day time.Time `orm:\"day,type:date,notnull\"`", "Clock *time.Time `orm:\"clock,type:time(3)\"`", "Sent time.Time `orm:\"sent,type:datetimeoffset,notnull\"`", "Wide string `orm:\"wide,type:nvarchar(20),notnull\"`", "Old *string `orm:\"old,type:text\"`", "N int64 `orm:\"n,type:int,notnull\"`",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the generated model has no %s:\n%s", want, buf.String())
		}
	}
}
