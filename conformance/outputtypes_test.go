package conformance_test

import (
	"context"
	"reflect"
	"testing"

	"liteorm.org/query"
)

type otDoc struct {
	ID   int64    `orm:"id,pk"`
	Tags []string `orm:"tags,codec:gob"`
	Ref  string   `orm:"ref,type:uniqueidentifier"`
	N    int64    `orm:"n"`
}

func (otDoc) TableName() string { return "ot_docs" }

// TestMSSQLReturningStorageTypes: on SQL Server, UPDATE … Returning and DELETE
// … Returning on a table with triggers (so the rows go through OUTPUT … INTO a
// table variable) return each row exactly as a plain SELECT of it does — a
// codec'd field whose codec stores bytes decodes, and a UNIQUEIDENTIFIER column
// declared with `type:` comes back in the same form.
func TestMSSQLReturningStorageTypes(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS ot_docs", "DROP TABLE IF EXISTS ot_log", "CREATE TABLE ot_log (what VARCHAR(10) NOT NULL)",
		"CREATE TABLE ot_docs (id BIGINT IDENTITY(1,1) PRIMARY KEY, tags VARBINARY(MAX) NULL, ref UNIQUEIDENTIFIER NOT NULL, n BIGINT NOT NULL)",
		"CREATE TRIGGER ot_docs_aud ON ot_docs AFTER UPDATE, DELETE AS BEGIN SET NOCOUNT ON; INSERT INTO ot_log (what) VALUES ('write'); END")
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS ot_docs")
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS ot_log")
	})
	doc := &otDoc{Tags: []string{"a", "b"}, Ref: "6F9619FF-8B86-D011-B42D-00C04FD430C8"}
	if err := query.NewRepo[otDoc](db).Insert(ctx, doc); err != nil {
		t.Fatal(err)
	}

	got, err := query.Update[otDoc](db).Set(query.Col[int64]("n").To(1)).Where("id = ?", doc.ID).Returning(ctx)
	if err != nil {
		t.Fatalf("UPDATE Returning: %v", err)
	}
	want, err := query.Select[otDoc](db).Where("id = ?", doc.ID).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want.N != 1 || !reflect.DeepEqual(want.Tags, doc.Tags) {
		t.Fatalf("SELECT = %+v", want)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("UPDATE Returning = %+v, want %+v as SELECT returns it", got, want)
	}

	gone, err := query.Delete[otDoc](db).Where("id = ?", doc.ID).Returning(ctx)
	if err != nil {
		t.Fatalf("DELETE Returning: %v", err)
	}
	if len(gone) != 1 || !reflect.DeepEqual(gone[0], want) {
		t.Errorf("DELETE Returning = %+v, want %+v as SELECT returned it", gone, want)
	}
}
