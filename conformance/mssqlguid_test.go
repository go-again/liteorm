package conformance_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type guidParent[K, N any] struct {
	ID   K               `orm:"id,pk,type:uniqueidentifier,default:(NEWID()),omitzero"`
	Ref  N               `orm:"ref,type:uniqueidentifier"`
	Note string          `orm:"note,type:varchar(20),unique"`
	Kids []guidKid[K, N] `orm:"fk:parent_id"`
	Tags []guidTag[K]    `orm:"m2m:guid_links,joinfk:parent_id,joinref:tag_id"`
}

func (guidParent[K, N]) TableName() string { return "guid_parents" }

type guidKid[K, N any] struct {
	ID       K                 `orm:"id,pk,type:uniqueidentifier,default:(NEWID()),omitzero"`
	ParentID N                 `orm:"parent_id,type:uniqueidentifier"`
	Parent   *guidParent[K, N] `orm:"fk:parent_id"`
}

func (guidKid[K, N]) TableName() string { return "guid_kids" }

type guidTag[K any] struct {
	ID   K      `orm:"id,pk,type:uniqueidentifier,default:(NEWID()),omitzero"`
	Name string `orm:"name"`
}

func (guidTag[K]) TableName() string { return "guid_tags" }

// guidText is the text of an id of any of the types the test reads one as.
func guidText(t *testing.T, id any) string {
	t.Helper()
	switch v := id.(type) {
	case string:
		return v // as it was read
	case *string:
		return *v
	case uuid.UUID:
		return v.String()
	case *uuid.UUID:
		return v.String()
	case uuid.NullUUID:
		return v.UUID.String()
	case sql.Null[uuid.UUID]:
		return v.V.String()
	case mssqldriver.UniqueIdentifier:
		return strings.ToLower(v.String())
	case *mssqldriver.UniqueIdentifier:
		return strings.ToLower(v.String())
	case mssqldriver.NullUniqueIdentifier:
		return strings.ToLower(v.UUID.String())
	}
	t.Fatalf("no text for a %T", id)
	return ""
}

// wrappedConnector hides the driver's connector, as a tracing one does.
type wrappedConnector struct{ driver.Connector }

// TestMSSQLUniqueIdentifier: a UNIQUEIDENTIFIER is read as the id that the server
// shows as its text, into every type that holds one and on every way to read it,
// whether or not the DSN has the driver convert the byte order. The exception are the
// driver's own types when it does: they read back what they stored, which is another id
// than the server shows.
func TestMSSQLUniqueIdentifier(t *testing.T) {
	openMSSQL(t) // skips without a server
	dsn, err := url.Parse(os.Getenv("LITEORM_MSSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	for _, conversion := range []string{"", "false", "true"} {
		u := *dsn
		if conversion != "" {
			q := u.Query()
			q.Set("guid conversion", conversion)
			u.RawQuery = q.Encode()
		}
		for name, open := range map[string]func() (*liteorm.DB, error){
			"Open": func() (*liteorm.DB, error) { return mssql.Open(t.Context(), u.String()) },
			"OpenConnector": func() (*liteorm.DB, error) {
				c, err := mssqldriver.NewConnector(u.String())
				if err != nil {
					return nil, err
				}
				return mssql.OpenConnector(t.Context(), wrappedConnector{c})
			},
		} {
			t.Run("conversion="+conversion+"/"+name, func(t *testing.T) {
				db, err := open()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				driverID := func(s string) (id mssqldriver.UniqueIdentifier) {
					if err := id.Scan(s); err != nil {
						t.Fatal(err)
					}
					return id
				}
				text := func(s string) string { return s }
				driverText := text
				if conversion == "true" {
					driverText = otherOrder
				}
				t.Run("string", func(t *testing.T) { testGUID(t, db, text, text, text, text) })
				t.Run("*string", func(t *testing.T) { testGUID(t, db, text, text, text, func(s string) *string { return &s }) })
				t.Run("uuid.UUID", func(t *testing.T) { testGUID(t, db, text, text, uuid.MustParse, uuid.MustParse) })
				t.Run("*uuid.UUID", func(t *testing.T) {
					testGUID(t, db, text, text, uuid.MustParse, func(s string) *uuid.UUID { id := uuid.MustParse(s); return &id })
				})
				t.Run("uuid.NullUUID", func(t *testing.T) {
					testGUID(t, db, text, text, uuid.MustParse, func(s string) uuid.NullUUID { return uuid.NullUUID{UUID: uuid.MustParse(s), Valid: true} })
				})
				t.Run("sql.Null", func(t *testing.T) {
					testGUID(t, db, text, text, uuid.MustParse, func(s string) sql.Null[uuid.UUID] { return sql.Null[uuid.UUID]{V: uuid.MustParse(s), Valid: true} })
				})
				t.Run("UniqueIdentifier", func(t *testing.T) { testGUID(t, db, driverText, driverText, driverID, driverID) })
				t.Run("NullUniqueIdentifier", func(t *testing.T) {
					testGUID(t, db, driverText, driverText, driverID, func(s string) mssqldriver.NullUniqueIdentifier {
						return mssqldriver.NullUniqueIdentifier{UUID: driverID(s), Valid: true}
					})
				})
				if conversion == "true" {
					return // the driver's types don't go with others then
				}
				t.Run("*UniqueIdentifier", func(t *testing.T) {
					testGUID(t, db, text, text, driverID, func(s string) *mssqldriver.UniqueIdentifier { id := driverID(s); return &id })
				})
				t.Run("text key, driver reference", func(t *testing.T) { testGUID(t, db, text, text, text, driverID) })
				t.Run("uuid key, driver reference", func(t *testing.T) { testGUID(t, db, text, text, uuid.MustParse, driverID) })
			})
		}
	}
}

// otherOrder returns the id whose bytes are those of id with the first three groups reversed.
func otherOrder(id string) string {
	return id[6:8] + id[4:6] + id[2:4] + id[:2] + "-" + id[11:13] + id[9:11] + "-" + id[16:18] + id[14:16] + id[18:]
}

// testGUID reads and writes ids as a K and references as an N, made by key and ref.
// serverKey and serverRef give the id that the server shows for one that such a value shows,
// and the other way round.
func testGUID[K, N any](t *testing.T, db *liteorm.DB, serverKey, serverRef func(string) string, key func(string) K, ref func(string) N) {
	type parent = guidParent[K, N]
	type kid = guidKid[K, N]
	type tag = guidTag[K]
	ctx := context.Background()
	drop := func() { dropTables(t, db, "guid_links", "guid_kids", "guid_parents", "guid_tags") }
	drop()
	defer drop()
	if err := orm.AutoMigrateAll(ctx, db, []any{parent{}, kid{}, tag{}}); err != nil {
		t.Fatal(err)
	}
	const a, b = "b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", "00112233-4455-6677-8899-aabbccddeeff"
	stored := func(col, note string) string {
		t.Helper()
		got, err := query.RawWithMarkers[struct{ V string }](ctx, db, "SELECT LOWER(CAST("+col+" AS CHAR(36))) AS v FROM guid_parents WHERE note = ?", note)
		if err != nil || len(got) != 1 {
			t.Fatalf("the stored %s of %s: %v, %v", col, note, got, err)
		}
		return got[0].V
	}
	check := func(what string, id any, err error, want string) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		} else if got := guidText(t, id); got != want {
			t.Errorf("%s = %s, want %s", what, got, want)
		}
	}
	repo := orm.NewRepo[parent](db)

	p := parent{ID: key(a), Ref: ref(b), Note: "own"}
	if err := repo.Create(ctx, &p); err != nil {
		t.Fatal(err)
	}
	check("the stored id", stored("id", "own"), nil, serverKey(a))
	check("the stored reference", stored("ref", "own"), nil, serverRef(b))
	check("the id after Create", p.ID, nil, a)

	made := parent{Ref: ref(b), Note: "made"}
	err := repo.Create(ctx, &made)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	check("a generated id after Create", made.ID, nil, serverKey(stored("id", "made")))
	batch := []*parent{{Ref: ref(a), Note: "b1"}, {Ref: ref(a), Note: "b2"}}
	err = repo.CreateInBatches(ctx, batch, 10)
	if err != nil {
		t.Fatalf("a batch: %v", err)
	}
	check("a generated id after a batch", batch[1].ID, nil, serverKey(stored("id", "b2")))
	const c, d = "c0000000-0102-4304-8506-0708090a0b0c", "d0000000-0102-4304-8506-0708090a0b0c"
	many := []parent{{ID: key(c), Ref: ref(a), Note: "m1"}, {ID: key(d), Ref: ref(a), Note: "m2"}}
	err = query.NewRepo[parent](db).InsertMany(ctx, many)
	if err != nil {
		t.Fatalf("InsertMany: %v", err)
	}
	check("the id stored by InsertMany", stored("id", "m2"), nil, serverKey(d))
	up := parent{Ref: ref(a), Note: "made"}
	err = repo.Upsert(ctx, &up, query.OnConflict("note").DoUpdate("ref"))
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	check("the id after Upsert", up.ID, nil, serverKey(stored("id", "made")))
	check("the reference after Upsert", stored("ref", "made"), nil, serverRef(a))

	got, err := repo.Get(ctx, key(a))
	check("Get", got.ID, err, a)
	check("Get's reference", got.Ref, err, b)
	got.Note = "own"
	if err := repo.Update(ctx, &got); err != nil {
		t.Errorf("Update of what was read: %v", err)
	}
	found, err := query.Select[parent](db).Where("ref = ?", ref(b)).First(ctx)
	check("Where", found.ID, err, a)
	found, err = query.Select[parent](db).Filter(query.Col[N]("ref").Eq(ref(b))).First(ctx)
	check("Filter", found.ID, err, a)
	refs, err := query.Pluck(ctx, query.Select[parent](db).Where("note = ?", "own"), query.Col[N]("ref"))
	if err != nil || len(refs) != 1 {
		t.Errorf("Pluck = %v, %v", refs, err)
	} else {
		check("Pluck", refs[0], nil, b)
	}
	raw, err := query.RawWithMarkers[struct{ V N }](ctx, db, "SELECT ref AS v FROM guid_parents WHERE note = ?", "own")
	if err != nil || len(raw) != 1 {
		t.Errorf("Raw = %v, %v", raw, err)
	} else {
		check("Raw", raw[0].V, nil, b)
	}
	back, err := query.Update[parent](db).Set(query.Col[N]("ref").To(ref(a))).Where("note = ?", "b1").Returning(ctx)
	if err != nil || len(back) != 1 {
		t.Errorf("Returning = %v, %v", back, err)
	} else {
		check("Returning", back[0].ID, nil, serverKey(stored("id", "b1")))
	}
	var notes []string
	if err := repo.FindInBatches(ctx, 2, func(rows []parent) error {
		for _, r := range rows {
			notes = append(notes, r.Note)
			check("FindInBatches "+r.Note, r.ID, nil, serverKey(stored("id", r.Note)))
		}
		return nil
	}); err != nil {
		t.Errorf("FindInBatches: %v", err)
	}
	if slices.Sort(notes); strings.Join(notes, " ") != "b1 b2 m1 m2 made own" {
		t.Errorf("FindInBatches read %v", notes)
	}

	k := kid{ParentID: ref(a)}
	g := tag{Name: "x"}
	if err := orm.NewRepo[kid](db).Create(ctx, &k); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[tag](db).Create(ctx, &g); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach(ctx, db, "Tags", &got, &g); err != nil {
		t.Fatal(err)
	}
	upper := parent{ID: key(strings.ToUpper(a))}
	for what, rows := range map[string][]parent{"read": {got}, "own": {p}, "upper-case": {upper}} {
		if err := orm.Load[parent, kid](ctx, db, rows, "Kids"); err != nil || len(rows[0].Kids) != 1 {
			t.Errorf("Load of the %s row's has-many = %d rows, %v; want 1", what, len(rows[0].Kids), err)
		}
		if err := orm.Load[parent, tag](ctx, db, rows, "Tags"); err != nil || len(rows[0].Tags) != 1 {
			t.Errorf("Load of the %s row's many-to-many = %d rows, %v; want 1", what, len(rows[0].Tags), err)
		} else {
			check("the loaded tag", rows[0].Tags[0].ID, nil, guidText(t, g.ID))
		}
	}
	kids, err := orm.NewRepo[kid](db).Preload("Parent.Tags").Find(ctx)
	if err != nil || len(kids) != 1 || kids[0].Parent == nil || len(kids[0].Parent.Tags) != 1 {
		t.Errorf("Preload = %+v, %v", kids, err)
	} else {
		check("the preloaded parent", kids[0].Parent.ID, nil, a)
	}
}

// TestMSSQLUniqueIdentifierBytes: a []byte and an any get the driver's bytes of a
// UNIQUEIDENTIFIER, which find the row again, and a NULL is one in every type.
func TestMSSQLUniqueIdentifierBytes(t *testing.T) {
	ctx := t.Context()
	db := openMSSQL(t)
	const id = "b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	server := string([]byte{0x99, 0xbc, 0xee, 0xb0, 0x0b, 0x9c, 0xf8, 0x4e, 0xbb, 0x6d, 0x6b, 0xb9, 0xbd, 0x38, 0x0a, 0x11})
	type row struct {
		B  []byte
		P  *[]byte
		N  sql.Null[[]byte]
		A  any
		S  sql.NullString
		NA sql.Null[any]
	}
	q := "SELECT g AS b, g AS p, g AS n, g AS a, g AS s, g AS na FROM (SELECT CAST(? AS UNIQUEIDENTIFIER) AS g) x"
	got, err := query.RawWithMarkers[row](ctx, db, q, id)
	if err != nil || len(got) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	r := got[0]
	a, _ := r.A.([]byte)
	na, _ := r.NA.V.([]byte)
	for name, b := range map[string][]byte{"[]byte": r.B, "*[]byte": *r.P, "sql.Null[[]byte]": r.N.V, "any": a, "sql.Null[any]": na} {
		if string(b) != server {
			t.Errorf("%s = %x, want the server's bytes %x", name, b, server)
		}
	}
	if r.S.String != id {
		t.Errorf("sql.NullString = %q, want %s", r.S.String, id)
	}
	type nulls struct {
		S *string
		U *uuid.UUID
		N uuid.NullUUID
		D mssqldriver.NullUniqueIdentifier
		T sql.NullString
		B []byte
	}
	none, err := query.Raw[nulls](ctx, db, "SELECT g AS s, g AS u, g AS n, g AS d, g AS t, g AS b FROM (SELECT CAST(NULL AS UNIQUEIDENTIFIER) AS g) x")
	if err != nil || len(none) != 1 || none[0].S != nil || none[0].U != nil || none[0].N.Valid || none[0].D.Valid || none[0].T.Valid || none[0].B != nil {
		t.Errorf("NULL = %+v, %v", none, err)
	}
	if one, err := query.Raw[struct{ S string }](ctx, db, "SELECT CAST(NULL AS UNIQUEIDENTIFIER) AS s"); err == nil {
		t.Errorf("NULL in a string = %+v, want an error", one)
	}
}

type guidNulls struct {
	ID   int64
	D    mssqldriver.NullUniqueIdentifier  `orm:"d,type:uniqueidentifier"`
	PD   *mssqldriver.NullUniqueIdentifier `orm:"pd,type:uniqueidentifier"`
	PU   *mssqldriver.UniqueIdentifier     `orm:"pu,type:uniqueidentifier"`
	N    uuid.NullUUID                     `orm:"n,type:uniqueidentifier"`
	PN   *uuid.UUID                        `orm:"pn,type:uniqueidentifier"`
	S    *string                           `orm:"s,type:uniqueidentifier"`
	Note string                            `orm:"note"`
}

func (guidNulls) TableName() string { return "guid_nulls" }

// TestMSSQLUniqueIdentifierNull: a NULL is stored by every type that holds one, also ahead of
// other columns.
func TestMSSQLUniqueIdentifierNull(t *testing.T) {
	type row = guidNulls
	ctx := t.Context()
	db := openMSSQL(t)
	dropTables(t, db, "guid_nulls")
	defer dropTables(t, db, "guid_nulls")
	if err := orm.AutoMigrate[row](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[row](db)
	r := row{Note: "a"}
	if err := repo.Create(ctx, &r); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := repo.CreateInBatches(ctx, []*row{{Note: "b"}, {Note: "c"}}, 2); err != nil {
		t.Errorf("CreateInBatches: %v", err)
	}
	if err := repo.Update(ctx, &r); err != nil {
		t.Errorf("Update: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE guid_nulls SET d = @p1, note = @p2 WHERE id = @p3", mssqldriver.NullUniqueIdentifier{}, "d", r.ID); err != nil {
		t.Errorf("ExecContext: %v", err)
	}
	got, err := repo.Get(ctx, r.ID)
	if err != nil || got.D.Valid || got.PD != nil || got.PU != nil || got.N.Valid || got.PN != nil || got.S != nil || got.Note != "d" {
		t.Errorf("read %+v, %v", got, err)
	}
}
