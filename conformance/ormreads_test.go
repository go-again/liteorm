package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The orm read-path scenarios: eager loads and association reads respect the
// target's soft-delete column, key lookups honor every read scope, and relation
// keys of different Go integer/nullable/pointer types still match.

// Writer is the owner of every relation kind; each target is soft-deletable.
type Writer struct {
	ID        int64
	Name      string
	ImprintID int64    `orm:"imprint_id"`
	Imprint   *Imprint `orm:"fk:imprint_id"`        // belongs-to
	Bio       *Bio     `orm:"fk:writer_id"`         // has-one
	Essays    []Essay  `orm:"fk:writer_id"`         // has-many
	Topics    []Topic  `orm:"m2m:rd_writer_topics"` // many-to-many
}

func (Writer) TableName() string { return "rd_writers" }

type Imprint struct {
	ID        int64
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (Imprint) TableName() string { return "rd_imprints" }

type Bio struct {
	ID        int64
	WriterID  int64 `orm:"writer_id"`
	Text      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (Bio) TableName() string { return "rd_bios" }

type Essay struct {
	ID        int64
	WriterID  int64 `orm:"writer_id"`
	Title     string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Remarks   []Remark     `orm:"fk:essay_id"`
}

func (Essay) TableName() string { return "rd_essays" }

type Remark struct {
	ID        int64
	EssayID   int64 `orm:"essay_id"`
	Body      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (Remark) TableName() string { return "rd_remarks" }

type Topic struct {
	ID        int64
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (Topic) TableName() string { return "rd_topics" }

// Ledger is a tenant-scoped, soft-deletable row with an AfterFind hook.
type Ledger struct {
	ID        int64
	TenantID  int64 `orm:"tenant_id"`
	Title     string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Seen      bool         `orm:"-"`
}

func (Ledger) TableName() string { return "rd_ledgers" }

func (l *Ledger) AfterFind(_ context.Context, ev *orm.Event[Ledger]) error {
	ev.Model.Seen = true
	return nil
}

func ledgerTenant(id int64) orm.Scope[Ledger] {
	return func(b *query.SelectBuilder[Ledger]) *query.SelectBuilder[Ledger] {
		return b.Filter(query.Col[int64]("tenant_id").Eq(id))
	}
}

// KeyOwner has an unsigned primary key; its children reference it through
// foreign keys of other Go types.
type KeyOwner struct {
	ID     uint
	Name   string
	Items  []KeyItem  `orm:"fk:key_owner_id"`
	Shorts []KeyShort `orm:"fk:key_owner_id"`
	Nulls  []KeyNull  `orm:"fk:key_owner_id"`
}

func (KeyOwner) TableName() string { return "rd_key_owners" }

type KeyItem struct {
	ID         uint
	KeyOwnerID *uint     `orm:"key_owner_id"`
	KeyOwner   *KeyOwner `orm:"fk:key_owner_id"`
}

func (KeyItem) TableName() string { return "rd_key_items" }

type KeyShort struct {
	ID         int64
	KeyOwnerID sql.NullInt16 `orm:"key_owner_id"`
	KeyOwner   *KeyOwner     `orm:"fk:key_owner_id"`
}

func (KeyShort) TableName() string { return "rd_key_shorts" }

// KeyNull has a generic sql.Null[T] foreign key.
type KeyNull struct {
	ID         int64
	KeyOwnerID sql.Null[int64] `orm:"key_owner_id"`
	KeyOwner   *KeyOwner       `orm:"fk:key_owner_id"`
}

func (KeyNull) TableName() string { return "rd_key_nulls" }

// Key32 has an int32 primary key referenced by a sql.NullInt32 foreign key.
type Key32 struct {
	ID   int32
	Name string
	Kids []Key32Kid `orm:"fk:key32_id"`
}

func (Key32) TableName() string { return "rd_key32s" }

type Key32Kid struct {
	ID      int64
	Key32ID sql.NullInt32 `orm:"key32_id"`
	Key32   *Key32        `orm:"fk:key32_id"`
}

func (Key32Kid) TableName() string { return "rd_key32_kids" }

var ormReadTables = []string{
	"rd_writer_topics", "rd_remarks", "rd_essays", "rd_bios", "rd_topics", "rd_writers", "rd_imprints",
	"rd_ledgers",
	"rd_key_items", "rd_key_shorts", "rd_key_nulls", "rd_key_owners", "rd_key32_kids", "rd_key32s",
}

func TestORMReadsSQLite(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "reads.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormReadScenarios(t, db)
}

func TestORMReadsPostgres(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres orm read scenarios")
	}
	db, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormReadScenarios(t, db)
}

func TestORMReadsMySQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL orm read scenarios")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormReadScenarios(t, db)
}

func TestORMReadsMariaDB(t *testing.T) {
	ormReadScenarios(t, openMariaDB(t))
}

func TestORMReadsMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server orm read scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ormReadScenarios(t, db)
}

func ormReadScenarios(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	for _, tbl := range ormReadTables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.AutoMigrateAll(ctx, db, []any{
		Imprint{}, Writer{}, Bio{}, Essay{}, Remark{}, Topic{}, Ledger{},
		KeyOwner{}, KeyItem{}, KeyShort{}, KeyNull{}, Key32{}, Key32Kid{},
	}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Run("LoadExcludesSoftDeleted", func(t *testing.T) { loadExcludesSoftDeleted(t, db) })
	t.Run("KeyLookupsHonorScopes", func(t *testing.T) { keyLookupsHonorScopes(t, db) })
	t.Run("RelationKeysAcrossGoTypes", func(t *testing.T) { relationKeysAcrossGoTypes(t, db) })
}

func create[T any](t *testing.T, db *liteorm.DB, vs ...*T) {
	t.Helper()
	for _, v := range vs {
		if err := orm.NewRepo[T](db).Create(context.Background(), v); err != nil {
			t.Fatalf("create %T: %v", v, err)
		}
	}
}

func softDelete[T any](t *testing.T, db *liteorm.DB, vs ...*T) {
	t.Helper()
	for _, v := range vs {
		if err := orm.NewRepo[T](db).Delete(context.Background(), v); err != nil {
			t.Fatalf("delete %T: %v", v, err)
		}
	}
}

func loadExcludesSoftDeleted(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	imp := &Imprint{Name: "gone"}
	create(t, db, imp)
	w := &Writer{Name: "w", ImprintID: imp.ID}
	create(t, db, w)
	softDelete(t, db, imp)

	liveBio, deadBio := &Bio{WriterID: w.ID, Text: "old"}, &Bio{WriterID: w.ID, Text: "older"}
	create(t, db, deadBio)
	softDelete(t, db, deadBio)

	live, dead := &Essay{WriterID: w.ID, Title: "live"}, &Essay{WriterID: w.ID, Title: "dead"}
	create(t, db, live, dead)
	softDelete(t, db, dead)

	r1, r2 := &Remark{EssayID: live.ID, Body: "kept"}, &Remark{EssayID: live.ID, Body: "hidden"}
	r3 := &Remark{EssayID: dead.ID, Body: "on dead essay"}
	create(t, db, r1, r2, r3)
	softDelete(t, db, r2)

	t1, t2 := &Topic{Name: "go"}, &Topic{Name: "sql"}
	create(t, db, t1, t2)
	if err := orm.Attach(ctx, db, "Topics", w, t1, t2); err != nil {
		t.Fatal(err)
	}
	softDelete(t, db, t2)

	fresh := func() []Writer { return []Writer{{ID: w.ID, ImprintID: imp.ID}} }

	t.Run("HasMany", func(t *testing.T) {
		ws := fresh()
		if err := orm.Load[Writer, Essay](ctx, db, ws, "Essays"); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Essays) != 1 || ws[0].Essays[0].Title != "live" {
			t.Errorf("Essays = %+v, want only the live essay", ws[0].Essays)
		}
		ws = fresh()
		if err := orm.Load[Writer, Essay](ctx, db, ws, "Essays", orm.LoadIncludeDeleted()); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Essays) != 2 {
			t.Errorf("Essays with deleted = %d, want 2", len(ws[0].Essays))
		}
	})

	t.Run("BelongsTo", func(t *testing.T) {
		ws := fresh()
		if err := orm.Load[Writer, Imprint](ctx, db, ws, "Imprint"); err != nil {
			t.Fatal(err)
		}
		if ws[0].Imprint != nil {
			t.Errorf("Imprint = %+v, want nil (soft-deleted)", ws[0].Imprint)
		}
		if err := orm.Load[Writer, Imprint](ctx, db, ws, "Imprint", orm.LoadIncludeDeleted()); err != nil {
			t.Fatal(err)
		}
		if ws[0].Imprint == nil || ws[0].Imprint.Name != "gone" {
			t.Errorf("Imprint with deleted = %+v, want the deleted imprint", ws[0].Imprint)
		}
	})

	t.Run("HasOne", func(t *testing.T) {
		ws := fresh()
		if err := orm.Load[Writer, Bio](ctx, db, ws, "Bio"); err != nil {
			t.Fatal(err)
		}
		if ws[0].Bio != nil {
			t.Errorf("Bio = %+v, want nil (only a soft-deleted bio exists)", ws[0].Bio)
		}
		if err := orm.Load[Writer, Bio](ctx, db, ws, "Bio", orm.LoadIncludeDeleted()); err != nil {
			t.Fatal(err)
		}
		if ws[0].Bio == nil || ws[0].Bio.Text != "older" {
			t.Errorf("Bio with deleted = %+v, want the deleted bio", ws[0].Bio)
		}
		create(t, db, liveBio)
		ws = fresh()
		if err := orm.Load[Writer, Bio](ctx, db, ws, "Bio"); err != nil {
			t.Fatal(err)
		}
		if ws[0].Bio == nil || ws[0].Bio.Text != "old" {
			t.Errorf("Bio = %+v, want the live bio", ws[0].Bio)
		}
	})

	t.Run("ManyToMany", func(t *testing.T) {
		ws := fresh()
		if err := orm.Load[Writer, Topic](ctx, db, ws, "Topics"); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Topics) != 1 || ws[0].Topics[0].Name != "go" {
			t.Errorf("Topics = %+v, want only the live topic", ws[0].Topics)
		}
		ws = fresh()
		if err := orm.Load[Writer, Topic](ctx, db, ws, "Topics", orm.LoadIncludeDeleted()); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Topics) != 2 {
			t.Errorf("Topics with deleted = %d, want 2", len(ws[0].Topics))
		}
	})

	t.Run("LoadPathTwoLevels", func(t *testing.T) {
		ws := fresh()
		if err := orm.LoadPath(ctx, db, ws, "Essays.Remarks"); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Essays) != 1 {
			t.Fatalf("Essays = %+v, want only the live essay", ws[0].Essays)
		}
		if rs := ws[0].Essays[0].Remarks; len(rs) != 1 || rs[0].Body != "kept" {
			t.Errorf("Remarks = %+v, want only the live remark", rs)
		}

		ws = fresh()
		if err := orm.LoadPath(ctx, db, ws, "Essays.Remarks", orm.LoadIncludeDeleted()); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Essays) != 2 {
			t.Fatalf("Essays with deleted = %d, want 2", len(ws[0].Essays))
		}
		remarks := 0
		for _, e := range ws[0].Essays {
			remarks += len(e.Remarks)
		}
		if remarks != 3 {
			t.Errorf("Remarks with deleted = %d, want 3", remarks)
		}

		ws = fresh()
		if err := orm.NewPreloader[Writer](db).With("Essays.Remarks", orm.LoadIncludeDeleted()).With("Topics").Load(ctx, ws); err != nil {
			t.Fatal(err)
		}
		if len(ws[0].Essays) != 2 || len(ws[0].Topics) != 1 {
			t.Errorf("preloader: Essays = %d (want 2), Topics = %d (want 1)", len(ws[0].Essays), len(ws[0].Topics))
		}

		// The paths that go through a relation load it once, in every order of the calls,
		// with deleted rows when one of them asks for them.
		ws = fresh()
		if err := orm.NewPreloader[Writer](db).With("Essays.Remarks", orm.LoadIncludeDeleted()).With("Essays").Load(ctx, ws); err != nil {
			t.Fatal(err)
		}
		if es := ws[0].Essays; len(es) != 2 || len(es[0].Remarks)+len(es[1].Remarks) != 3 {
			t.Errorf("preloader with a shared level: %+v, want 2 essays with 3 remarks", es)
		}
	})

	t.Run("AssociationCount", func(t *testing.T) {
		essays, err := orm.Assoc[Writer, Essay](db, "Essays", w)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := essays.Count(ctx); err != nil || n != 1 {
			t.Errorf("has-many Count = %d, %v; want 1", n, err)
		}
		topics, err := orm.Assoc[Writer, Topic](db, "Topics", w)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := topics.Count(ctx); err != nil || n != 1 {
			t.Errorf("many-to-many Count = %d, %v; want 1", n, err)
		}
	})
}

func keyLookupsHonorScopes(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	const tenantA, tenantB int64 = 1, 2
	a := &Ledger{TenantID: tenantA, Title: "a"}
	b := &Ledger{TenantID: tenantB, Title: "b"}
	gone := &Ledger{TenantID: tenantA, Title: "gone"}
	create(t, db, a, b, gone)
	softDelete(t, db, gone)
	repo := orm.NewRepo[Ledger](db)
	scopedA := repo.Scopes(ledgerTenant(tenantA))

	t.Run("Get", func(t *testing.T) {
		if _, err := repo.Where("1=0").Get(ctx, a.ID); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("Where(1=0).Get: err = %v, want ErrNoRows", err)
		}
		if _, err := repo.Filter(query.Col[int64]("tenant_id").Eq(tenantA)).Get(ctx, b.ID); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("Filter(tenant A).Get(tenant B row): err = %v, want ErrNoRows", err)
		}
		if _, err := scopedA.Get(ctx, b.ID); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("tenant A Get(tenant B row): err = %v, want ErrNoRows", err)
		}
		got, err := scopedA.Get(ctx, a.ID)
		if err != nil || got.Title != "a" || !got.Seen {
			t.Errorf("tenant A Get(own row) = %+v, %v; want row a with AfterFind run", got, err)
		}
		if _, err := repo.Get(ctx, gone.ID); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("Get(soft-deleted): err = %v, want ErrNoRows", err)
		}
		got, err = repo.IncludeDeleted().Get(ctx, gone.ID)
		if err != nil || got.Title != "gone" {
			t.Errorf("IncludeDeleted().Get(soft-deleted) = %+v, %v; want the deleted row", got, err)
		}
		if _, err := repo.OnlyDeleted().Get(ctx, a.ID); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("OnlyDeleted().Get(live row): err = %v, want ErrNoRows", err)
		}
	})

	t.Run("GetByKeys", func(t *testing.T) {
		rows, err := scopedA.GetByKeys(ctx, a.ID, b.ID, gone.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ID != a.ID || !rows[0].Seen {
			t.Errorf("tenant A GetByKeys = %+v, want only row a with AfterFind run", rows)
		}
		rows, err = scopedA.IncludeDeleted().GetByKeys(ctx, a.ID, b.ID, gone.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Errorf("tenant A IncludeDeleted GetByKeys = %d rows, want 2", len(rows))
		}
	})

	t.Run("FirstOrInit", func(t *testing.T) {
		v := Ledger{Title: "fresh"}
		found, err := scopedA.FirstOrInit(ctx, &v, query.Col[string]("title").Eq("b"))
		if err != nil {
			t.Fatal(err)
		}
		if found || v.Title != "fresh" || v.ID != 0 {
			t.Errorf("tenant A FirstOrInit(title=b) = found %v, %+v; want not found and v untouched", found, v)
		}
		found, err = scopedA.FirstOrInit(ctx, &v, query.Col[string]("title").Eq("a"))
		if err != nil || !found || v.ID != a.ID || !v.Seen {
			t.Errorf("tenant A FirstOrInit(title=a) = found %v, %+v, %v; want row a with AfterFind run", found, v, err)
		}
	})

	t.Run("FirstOrCreate", func(t *testing.T) {
		v := Ledger{TenantID: tenantA, Title: "b"}
		created, err := scopedA.FirstOrCreate(ctx, &v, query.Col[string]("title").Eq("b"))
		if err != nil {
			t.Fatal(err)
		}
		if !created || v.ID == b.ID || v.TenantID != tenantA {
			t.Errorf("tenant A FirstOrCreate(title=b) = created %v, %+v; want a new tenant A row", created, v)
		}
		again := Ledger{TenantID: tenantA, Title: "b"}
		created, err = scopedA.FirstOrCreate(ctx, &again, query.Col[string]("title").Eq("b"))
		if err != nil || created || again.ID != v.ID || !again.Seen {
			t.Errorf("tenant A FirstOrCreate again = created %v, %+v, %v; want the row just created", created, again, err)
		}
	})
}

func relationKeysAcrossGoTypes(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	o1, o2 := &KeyOwner{Name: "one"}, &KeyOwner{Name: "two"}
	create(t, db, o1, o2)
	id1, id2 := o1.ID, o2.ID
	create(t, db, &KeyItem{KeyOwnerID: &id1}, &KeyItem{KeyOwnerID: &id2}, &KeyItem{KeyOwnerID: &id2}, &KeyItem{})
	create(t, db, &KeyShort{KeyOwnerID: sql.NullInt16{Int16: int16(id1), Valid: true}}, &KeyShort{})
	create(t, db, &KeyNull{KeyOwnerID: sql.Null[int64]{V: int64(id2), Valid: true}}, &KeyNull{})

	t.Run("HasMany", func(t *testing.T) {
		owners := []KeyOwner{{ID: id1}, {ID: id2}}
		if err := orm.Load[KeyOwner, KeyItem](ctx, db, owners, "Items"); err != nil {
			t.Fatal(err)
		}
		if len(owners[0].Items) != 1 || len(owners[1].Items) != 2 {
			t.Errorf("Items over *uint FK = %d/%d, want 1/2", len(owners[0].Items), len(owners[1].Items))
		}
		if err := orm.Load[KeyOwner, KeyShort](ctx, db, owners, "Shorts"); err != nil {
			t.Fatal(err)
		}
		if len(owners[0].Shorts) != 1 || len(owners[1].Shorts) != 0 {
			t.Errorf("Shorts over NullInt16 FK = %d/%d, want 1/0", len(owners[0].Shorts), len(owners[1].Shorts))
		}
		if err := orm.Load[KeyOwner, KeyNull](ctx, db, owners, "Nulls"); err != nil {
			t.Fatal(err)
		}
		if len(owners[0].Nulls) != 0 || len(owners[1].Nulls) != 1 {
			t.Errorf("Nulls over sql.Null[int64] FK = %d/%d, want 0/1", len(owners[0].Nulls), len(owners[1].Nulls))
		}
	})

	t.Run("BelongsTo", func(t *testing.T) {
		items, err := orm.NewRepo[KeyItem](db).OrderBy(query.Asc(query.Col[uint]("id"))).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[KeyItem, KeyOwner](ctx, db, items, "KeyOwner"); err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			switch {
			case it.KeyOwnerID == nil && it.KeyOwner != nil:
				t.Errorf("item %d with a nil FK loaded owner %+v", it.ID, it.KeyOwner)
			case it.KeyOwnerID != nil && (it.KeyOwner == nil || it.KeyOwner.ID != *it.KeyOwnerID):
				t.Errorf("item %d (fk %d) loaded owner %+v", it.ID, *it.KeyOwnerID, it.KeyOwner)
			}
		}
		shorts, err := orm.NewRepo[KeyShort](db).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[KeyShort, KeyOwner](ctx, db, shorts, "KeyOwner"); err != nil {
			t.Fatal(err)
		}
		for _, s := range shorts {
			if s.KeyOwnerID.Valid != (s.KeyOwner != nil) {
				t.Errorf("short %d (fk %+v) loaded owner %+v", s.ID, s.KeyOwnerID, s.KeyOwner)
			}
		}
		nulls, err := orm.NewRepo[KeyNull](db).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[KeyNull, KeyOwner](ctx, db, nulls, "KeyOwner"); err != nil {
			t.Fatal(err)
		}
		for _, n := range nulls {
			if n.KeyOwnerID.Valid != (n.KeyOwner != nil) {
				t.Errorf("null %d (fk %+v) loaded owner %+v", n.ID, n.KeyOwnerID, n.KeyOwner)
			}
		}
	})

	t.Run("Int32AndNullInt32", func(t *testing.T) {
		k := &Key32{Name: "k"}
		create(t, db, k)
		create(t, db, &Key32Kid{Key32ID: sql.NullInt32{Int32: k.ID, Valid: true}}, &Key32Kid{})
		parents := []Key32{{ID: k.ID}}
		if err := orm.Load[Key32, Key32Kid](ctx, db, parents, "Kids"); err != nil {
			t.Fatal(err)
		}
		if len(parents[0].Kids) != 1 {
			t.Errorf("Kids over int32/NullInt32 = %d, want 1", len(parents[0].Kids))
		}
		kids, err := orm.NewRepo[Key32Kid](db).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.Load[Key32Kid, Key32](ctx, db, kids, "Key32"); err != nil {
			t.Fatal(err)
		}
		for _, kid := range kids {
			if kid.Key32ID.Valid != (kid.Key32 != nil) {
				t.Errorf("kid %d (fk %+v) loaded parent %+v", kid.ID, kid.Key32ID, kid.Key32)
			}
		}
	})
}
