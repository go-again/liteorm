package conformance_test

import (
	"bytes"
	"context"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type rowVersioned struct {
	ID      int64   `orm:"id,pk"`
	Name    string  `orm:"name"`
	Owner   *string `orm:"owner,type:sysname"`
	Kind    *string `orm:"kind,type:[dbo].[row_kind]"`
	Version []byte  `orm:"version,type:rowversion,readonly"`
}

func (rowVersioned) TableName() string { return "row_versioned" }

// TestMSSQLReturnsDeclaredTypes: an UPDATE and a DELETE return rows of types that the table
// variable they come through can't have as they are: a ROWVERSION, which no statement can
// write, and types that are NOT NULL by themselves. The columns that AutoMigrate makes of those
// take a NULL, as the field without notnull says.
func TestMSSQLReturnsDeclaredTypes(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	drop := []string{"DROP TABLE IF EXISTS row_versioned", "DROP TYPE IF EXISTS row_kind"}
	execAll(t, db, append(drop, "CREATE TYPE row_kind FROM VARCHAR(8) NOT NULL")...)
	t.Cleanup(func() { execAll(t, db, drop...) })
	if err := orm.AutoMigrate[rowVersioned](ctx, db); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "ALTER TABLE row_versioned DROP COLUMN owner", "INSERT INTO row_versioned (name) VALUES ('old')")
	if err := orm.AutoMigrate[rowVersioned](ctx, db); err != nil { // adds the column to a table with a row
		t.Fatal(err)
	}
	row := rowVersioned{Name: "a"}
	if err := orm.NewRepo[rowVersioned](db).Create(ctx, &row); err != nil {
		t.Fatal(err)
	}
	name := query.Col[string]("name")
	got, err := query.Update[rowVersioned](db).Set(name.To("b")).Filter(name.Eq("a")).Returning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := query.Select[rowVersioned](db).Filter(name.Eq("b")).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Version) != 8 || !bytes.Equal(got[0].Version, stored.Version) || bytes.Equal(got[0].Version, row.Version) {
		t.Errorf("the update returned %+v, and the row is %+v", got, stored)
	}
	changes, err := query.Update[rowVersioned](db).Set(name.To("c")).Filter(name.Eq("b")).ReturningChanges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || !bytes.Equal(changes[0].Before.Version, stored.Version) || bytes.Equal(changes[0].After.Version, stored.Version) {
		t.Errorf("the update returned the changes %+v of %+v", changes, stored)
	}
	deleted, err := query.Delete[rowVersioned](db).Filter(name.Eq("c")).Returning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || !bytes.Equal(deleted[0].Version, changes[0].After.Version) {
		t.Errorf("the delete returned %+v, want %+v", deleted, changes[0].After)
	}
}
