package conformance_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ukOwner and ukItem hold the two sides of one relation in fields of the types O and I.
type ukOwner[O, I any] struct {
	ID    O              `orm:"id,pk,type:uuid,noauto"`
	Items []ukItem[O, I] `orm:"fk:owner_id"`
}

type ukItem[O, I any] struct {
	ID      int64
	OwnerID I              `orm:"owner_id,type:uuid"`
	Owner   *ukOwner[O, I] `orm:"fk:owner_id"`
}

func (ukOwner[O, I]) TableName() string { return "uk_owners" }
func (ukItem[O, I]) TableName() string  { return "uk_items" }

// TestUUIDKeyTypes: a relation between two UUID columns loads its rows whatever types the
// fields are of, or is an error. A []byte has the bytes in the server's order, and matches
// a []byte alone.
func TestUUIDKeyTypes(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendPostgres && b.id != conformance.BackendMSSQL {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			id := uuid.MustParse("b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11")
			t.Run("uuid.UUID and string", func(t *testing.T) { ukRelation[uuid.UUID, string](t, b.db, id, false) })
			t.Run("string and uuid.NullUUID", func(t *testing.T) { ukRelation[string, uuid.NullUUID](t, b.db, id.String(), false) })
			t.Run("uuid.UUID and []byte", func(t *testing.T) { ukRelation[uuid.UUID, []byte](t, b.db, id, true) })
			t.Run("string and []byte", func(t *testing.T) { ukRelation[string, []byte](t, b.db, id.String(), true) })
			t.Run("[]byte and string", func(t *testing.T) { ukRelation[[]byte, string](t, b.db, id[:], true) })
			t.Run("[]byte and uuid.UUID", func(t *testing.T) { ukRelation[[]byte, uuid.UUID](t, b.db, id[:], true) })
			t.Run("[]byte twice", func(t *testing.T) { ukRelation[[]byte, []byte](t, b.db, id[:], false) })
		})
	}
}

func ukRelation[O, I any](t *testing.T, db *liteorm.DB, id O, refused bool) {
	ctx := t.Context()
	typ := "uuid"
	if db.Dialect().Name() == "mssql" {
		typ = "uniqueidentifier"
	}
	dropTables(t, db, "uk_items", "uk_owners")
	t.Cleanup(func() { dropTables(t, db, "uk_items", "uk_owners") })
	key := "bigint GENERATED ALWAYS AS IDENTITY"
	if typ != "uuid" {
		key = "bigint IDENTITY"
	}
	execAll(t, db, "CREATE TABLE uk_owners (id "+typ+" PRIMARY KEY)", "CREATE TABLE uk_items (id "+key+" PRIMARY KEY, owner_id "+typ+")")
	owner := ukOwner[O, I]{ID: id}
	if err := orm.NewRepo[ukOwner[O, I]](db).Create(ctx, &owner); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, "INSERT INTO uk_items (owner_id) SELECT id FROM uk_owners")
	owners, err := orm.NewRepo[ukOwner[O, I]](db).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items, err := orm.NewRepo[ukItem[O, I]](db).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, err error, found bool) {
		t.Helper()
		switch {
		case refused && (err == nil || !strings.Contains(err.Error(), "give both fields the same type")):
			t.Errorf("%s: %v, want an error about the types of the keys", what, err)
		case !refused && (err != nil || !found):
			t.Errorf("%s: found %t, %v; want the row", what, found, err)
		}
	}
	err = orm.Load[ukOwner[O, I], ukItem[O, I]](ctx, db, owners, "Items")
	check("has-many", err, len(owners[0].Items) == 1)
	err = orm.Load[ukItem[O, I], ukOwner[O, I]](ctx, db, items, "Owner")
	check("belongs-to", err, items[0].Owner != nil)

	// A key that is copied to the other side is the same id there, or an error.
	execAll(t, db, "DELETE FROM uk_items", "DELETE FROM uk_owners")
	graph := ukOwner[O, I]{ID: id, Items: []ukItem[O, I]{{}}}
	err = orm.NewRepo[ukOwner[O, I]](db).CreateWithRelations(ctx, &graph)
	if refused {
		if err == nil || !strings.Contains(err.Error(), "cannot hold the") {
			t.Errorf("CreateWithRelations: %v, want an error about the types of the keys", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	n, err := query.Raw[int64](ctx, db, "SELECT count(*) FROM uk_items i JOIN uk_owners o ON o.id = i.owner_id")
	if err != nil || n[0] != 1 {
		t.Errorf("%v items have the id of their owner, %v; want one", n, err)
	}
}
