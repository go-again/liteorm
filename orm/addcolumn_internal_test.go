package orm

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type addedColumns struct {
	ID    int64
	Level int64  `orm:"level,notnull,default:3"`
	Kind  string `orm:"kind,notnull,size:20,default:staff"`
	Plain int64  `orm:"plain,notnull"`
	Loose int64  `orm:"loose,default:3"`
	None  *int64 `orm:"none,notnull,default:null"`
	Empty *int64 `orm:"empty,notnull,default:(NULL)"`
	Self  int64  `orm:"self,notnull,default:(-)"`
	Owner string `orm:"owner,notnull,type:sysname"`
	Given string `orm:"given,notnull,type:sysname,default:a"`
}

// TestAddColumnSQL_NotNull: an added column is NOT NULL when it has a default to put into the
// rows that exist.
func TestAddColumnSQL_NotNull(t *testing.T) {
	s, err := SchemaOf[addedColumns]()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		d    dialect.Dialect
		want map[string]string
	}{
		{sqlgen.SQLite, map[string]string{
			"level": `ALTER TABLE "t" ADD COLUMN "level" INTEGER NOT NULL DEFAULT 3`,
			"kind":  `ALTER TABLE "t" ADD COLUMN "kind" TEXT NOT NULL DEFAULT 'staff'`,
			"plain": `ALTER TABLE "t" ADD COLUMN "plain" INTEGER`,
			"loose": `ALTER TABLE "t" ADD COLUMN "loose" INTEGER DEFAULT 3`,
			"none":  `ALTER TABLE "t" ADD COLUMN "none" INTEGER DEFAULT null`,
			"empty": `ALTER TABLE "t" ADD COLUMN "empty" INTEGER DEFAULT (NULL)`,
			"self":  `ALTER TABLE "t" ADD COLUMN "self" INTEGER`,
		}},
		{sqlgen.Postgres, map[string]string{
			"level": `ALTER TABLE "t" ADD COLUMN "level" BIGINT NOT NULL DEFAULT 3`,
			"plain": `ALTER TABLE "t" ADD COLUMN "plain" BIGINT`,
		}},
		{sqlgen.MySQL, map[string]string{
			"level": "ALTER TABLE `t` ADD COLUMN `level` BIGINT NOT NULL DEFAULT 3",
			"plain": "ALTER TABLE `t` ADD COLUMN `plain` BIGINT",
		}},
		{sqlgen.MSSQL, map[string]string{
			"level": "ALTER TABLE [t] ADD [level] BIGINT NOT NULL DEFAULT 3 WITH VALUES",
			"plain": "ALTER TABLE [t] ADD [plain] BIGINT",
			"owner": "ALTER TABLE [t] ADD [owner] sysname NULL",
			"given": "ALTER TABLE [t] ADD [given] sysname NOT NULL DEFAULT 'a' WITH VALUES",
		}},
	} {
		for col, want := range tt.want {
			if got := addColumnSQL("t", s.fieldByColumn(col), tt.d); got != want {
				t.Errorf("%s: %s\nwant %s", tt.d.Name(), got, want)
			}
		}
	}
}

// TestColumnDef_NullOfNamedType: a column of a type that can be NOT NULL by itself says that
// it holds NULLs, unless it is notnull or a key.
func TestColumnDef_NullOfNamedType(t *testing.T) {
	s, err := SchemaOf[struct {
		ID    string  `orm:"id,pk,type:sysname"`
		Owner *string `orm:"owner,type:sysname"`
		Given string  `orm:"given,notnull,type:sysname"`
		Ref   string  `orm:"ref,type:uniqueidentifier"`
	}]()
	if err != nil {
		t.Fatal(err)
	}
	for col, want := range map[string]string{"id": "[id] sysname PRIMARY KEY", "owner": "[owner] sysname NULL", "given": "[given] sysname NOT NULL", "ref": "[ref] uniqueidentifier"} {
		if got := columnDef(s.fieldByColumn(col), sqlgen.MSSQL, true); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	if got := columnDef(s.fieldByColumn("owner"), sqlgen.Postgres, true); got != `"owner" sysname` {
		t.Errorf("on Postgres %s", got)
	}
}
