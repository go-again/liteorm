package orm

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type sdNullGenericRow struct {
	ID        int64
	DeletedAt sql.Null[time.Time] `orm:"deleted_at,softdelete"`
}

func (sdNullGenericRow) TableName() string { return "sd_null_generic_rows" }

// wrSoftHooked records the soft-delete field its AfterDelete hook sees.
type wrSoftHooked struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
}

func (wrSoftHooked) TableName() string { return "wr_soft_hookeds" }

var wrSoftHookedSeen sql.NullTime

func (v *wrSoftHooked) AfterDelete(context.Context, *Event[wrSoftHooked]) error {
	wrSoftHookedSeen = v.DeletedAt
	return nil
}

// softDeleteArg returns the deletion time bound to the soft Delete recorded in
// rec, the first argument of its only statement.
func boundDeletedAt(t *testing.T, rec *recordSession) time.Time {
	t.Helper()
	if len(rec.stmts) != 1 || len(rec.args[0]) == 0 {
		t.Fatalf("statements = %q, want one UPDATE", rec.stmts)
	}
	at, ok := rec.args[0][0].(time.Time)
	if !ok || at.IsZero() {
		t.Fatalf("deletion time argument = %v, want a time", rec.args[0][0])
	}
	return at
}

// A soft Delete sets the model's soft-delete field to the deletion time it
// wrote, for every accepted field type, before the After hook runs.
func TestSoftDeleteStampsTheModel(t *testing.T) {
	ctx := context.Background()
	t.Run("*time.Time", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoft{ID: 1}
		if err := NewRepo[wrSoft](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if at := boundDeletedAt(t, rec); v.DeletedAt == nil || !v.DeletedAt.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
	})
	t.Run("sql.NullTime", func(t *testing.T) {
		wrSoftHookedSeen = sql.NullTime{}
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoftHooked{ID: 1}
		if err := NewRepo[wrSoftHooked](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		at := boundDeletedAt(t, rec)
		if !v.DeletedAt.Valid || !v.DeletedAt.Time.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
		if wrSoftHookedSeen != v.DeletedAt {
			t.Errorf("AfterDelete saw %v, want %v", wrSoftHookedSeen, v.DeletedAt)
		}
	})
	t.Run("sql.Null[time.Time]", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &sdNullGenericRow{ID: 1}
		if err := NewRepo[sdNullGenericRow](rec).Delete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if at := boundDeletedAt(t, rec); !v.DeletedAt.Valid || !v.DeletedAt.V.Equal(at) {
			t.Errorf("DeletedAt = %v, want %v", v.DeletedAt, at)
		}
	})
	t.Run("ForceDelete leaves it", func(t *testing.T) {
		rec := &recordSession{d: sqlgen.SQLite}
		v := &wrSoft{ID: 1}
		if err := NewRepo[wrSoft](rec).ForceDelete(ctx, v); err != nil {
			t.Fatal(err)
		}
		if v.DeletedAt != nil {
			t.Errorf("DeletedAt = %v after a hard delete, want nil", v.DeletedAt)
		}
	})
}

type stampNullGeneric struct {
	ID        int64
	CreatedAt sql.Null[time.Time] `orm:"created_at,autocreatetime"`
	UpdatedAt sql.Null[time.Time] `orm:"updated_at,autoupdatetime"`
}

func (stampNullGeneric) TableName() string { return "stamp_null_generics" }

// Auto timestamps stamp a sql.Null[time.Time] field like the other nullable
// time types, and an autocreatetime one only while it is unset.
func TestAutoTimesStampNullGeneric(t *testing.T) {
	ctx := context.Background()
	rec := &recordSession{d: sqlgen.SQLite}
	v := &stampNullGeneric{}
	if err := NewRepo[stampNullGeneric](rec).Create(ctx, v); err != nil {
		t.Fatal(err)
	}
	if !v.CreatedAt.Valid || !v.UpdatedAt.Valid {
		t.Fatalf("after Create: CreatedAt = %v, UpdatedAt = %v, want both set", v.CreatedAt, v.UpdatedAt)
	}
	created := v.CreatedAt
	v.ID = 1
	if err := NewRepo[stampNullGeneric](rec).Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	if v.CreatedAt != created {
		t.Errorf("Update changed CreatedAt to %v", v.CreatedAt)
	}
}

type asOwner struct {
	ID    int64
	Items []asItem
	Tags  []asTag `orm:"m2m:as_owner_tags"`
}

func (asOwner) TableName() string { return "as_owners" }

type asItem struct {
	ID        int64
	AsOwnerID *int64
}

func (asItem) TableName() string { return "as_items" }

type asTag struct {
	ID   int64
	Name string
}

func (asTag) TableName() string { return "as_tags" }

// Linking a target whose key is zero (never created) is an error naming the
// association and the target's position, and runs nothing, even when other
// targets in the call are valid.
func TestAssociationLinkRejectsZeroKeyTarget(t *testing.T) {
	ctx := context.Background()
	owner := &asOwner{ID: 1}
	cases := map[string]struct {
		run  func(*recordSession) error
		want string
	}{
		"has-many Attach": {
			run: func(rec *recordSession) error {
				a, err := AssociationOf[asOwner, asItem](rec, owner, "Items")
				if err != nil {
					return err
				}
				return a.Attach(ctx, &asItem{ID: 5}, &asItem{})
			},
			want: "orm: Attach on asOwner.Items: target 1 has a zero key",
		},
		"has-many Replace": {
			run: func(rec *recordSession) error {
				a, err := AssociationOf[asOwner, asItem](rec, owner, "Items")
				if err != nil {
					return err
				}
				return a.Replace(ctx, &asItem{})
			},
			want: "orm: Replace on asOwner.Items: target 0 has a zero key",
		},
		"many-to-many Attach": {
			run: func(rec *recordSession) error {
				a, err := AssociationOf[asOwner, asTag](rec, owner, "Tags")
				if err != nil {
					return err
				}
				return a.Attach(ctx, &asTag{ID: 5}, &asTag{})
			},
			want: "orm: Attach on asOwner.Tags: target 1 has a zero key",
		},
		"Attach": {
			run: func(rec *recordSession) error {
				return Attach[asOwner, asTag](ctx, rec, owner, "Tags", &asTag{ID: 5}, &asTag{})
			},
			want: "orm: Attach on asOwner.Tags: target 1 has a zero key",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordSession{d: sqlgen.SQLite}
			err := c.run(rec)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("err = %v, want it to start with %q", err, c.want)
			}
			if len(rec.stmts) != 0 {
				t.Errorf("statements ran: %q", rec.stmts)
			}
		})
	}
}

// Linking to an owner that was never created, or to a nil owner, is an error
// that runs nothing: it would take the targets away from the owner they have.
func TestAssociationLinkRejectsZeroKeyOwner(t *testing.T) {
	ctx := context.Background()
	link := map[string]func(*recordSession, *asOwner) error{
		"Attach on asOwner.Items": func(rec *recordSession, o *asOwner) error {
			a, err := AssociationOf[asOwner, asItem](rec, o, "Items")
			if err != nil {
				return err
			}
			return a.Attach(ctx, &asItem{ID: 5})
		},
		"Replace on asOwner.Items": func(rec *recordSession, o *asOwner) error {
			a, err := AssociationOf[asOwner, asItem](rec, o, "Items")
			if err != nil {
				return err
			}
			return a.Replace(ctx, &asItem{ID: 5})
		},
		"Attach on asOwner.Tags": func(rec *recordSession, o *asOwner) error {
			a, err := AssociationOf[asOwner, asTag](rec, o, "Tags")
			if err != nil {
				return err
			}
			return a.Attach(ctx, &asTag{ID: 5})
		},
		"Replace on asOwner.Tags": func(rec *recordSession, o *asOwner) error {
			a, err := AssociationOf[asOwner, asTag](rec, o, "Tags")
			if err != nil {
				return err
			}
			return a.Replace(ctx, &asTag{ID: 5})
		},
		"Attach on asOwner.Tags with the function": func(rec *recordSession, o *asOwner) error {
			return Attach[asOwner, asTag](ctx, rec, o, "Tags", &asTag{ID: 5})
		},
	}
	for name, run := range link {
		for want, owner := range map[string]*asOwner{
			`the owner has a zero key "id"`:   {},
			"the owner is a nil *orm.asOwner": nil,
		} {
			t.Run(name+"/"+want, func(t *testing.T) {
				rec := &recordSession{d: sqlgen.SQLite}
				err := run(rec, owner)
				name, _, _ := strings.Cut(name, " with ")
				if err == nil || !strings.HasPrefix(err.Error(), "orm: "+name+": "+want) {
					t.Errorf("err = %v, want it to start with %q", err, "orm: "+name+": "+want)
				}
				if len(rec.stmts) != 0 {
					t.Errorf("statements ran: %q", rec.stmts)
				}
			})
		}
	}
}

// Several links take one statement, except to insert them on SQL Server, where a MERGE
// fails when two of its rows have a key the server holds equal.
func TestLinkStatements(t *testing.T) {
	ctx := t.Context()
	owner := &asOwner{ID: 1}
	tags := []*asTag{{ID: 5}, {ID: 6}, {ID: 7}}
	for _, c := range []struct {
		d            dialect.Dialect
		attach, link string
		inserts      int
	}{
		{sqlgen.SQLite, `VALUES (?, ?), (?, ?), (?, ?) ON CONFLICT`, `IN (?, ?, ?)`, 1},
		{sqlgen.Postgres, `VALUES ($1, $2), ($3, $4), ($5, $6) ON CONFLICT`, `IN ($2, $3, $4)`, 1},
		{sqlgen.MySQL, `VALUES (?, ?), (?, ?), (?, ?) ON DUPLICATE KEY`, `IN (?, ?, ?)`, 1},
		{sqlgen.MSSQL, `USING (VALUES (@p1, @p2)) AS src`, `IN (@p2, @p3, @p4)`, 3},
	} {
		t.Run(c.d.Name(), func(t *testing.T) {
			rec := &recordSession{d: c.d}
			if err := Attach(ctx, rec, owner, "Tags", tags...); err != nil {
				t.Fatal(err)
			}
			if len(rec.stmts) != c.inserts || !strings.Contains(rec.stmts[0], c.attach) {
				t.Errorf("Attach ran %q, want %d with %q", rec.stmts, c.inserts, c.attach)
			}
			rec = &recordSession{d: c.d}
			if err := Detach(ctx, rec, owner, "Tags", tags...); err != nil {
				t.Fatal(err)
			}
			if len(rec.stmts) != 1 || !strings.Contains(rec.stmts[0], c.link) {
				t.Errorf("Detach ran %q, want one with %q", rec.stmts, c.link)
			}
		})
	}
}

type reOwner struct {
	ID    int64
	Notes []reNote `orm:"polymorphic:Owner"`
}

type reNote struct {
	ID        int64
	OwnerID   *int64
	OwnerType string
}

func (reOwner) TableName() string { return "re_owners" }
func (reNote) TableName() string  { return "re_notes" }

// TestReplaceStatements: Replace locks a link where the dialect can, detaches what is
// not in the list and links what isn't linked, and writes no other row.
func TestReplaceStatements(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		d                 dialect.Dialect
		tags, items, poly []string
	}{
		{sqlgen.SQLite, []string{
			`SELECT "as_tag_id" FROM "as_owner_tags" WHERE "as_owner_id" = ? AND "as_tag_id" IS NOT NULL`,
			`DELETE FROM "as_owner_tags" WHERE "as_owner_id" = ? AND "as_tag_id" NOT IN (?, ?)`,
			`INSERT INTO "as_owner_tags" ("as_owner_id", "as_tag_id") VALUES (?, ?), (?, ?) ON CONFLICT ("as_owner_id", "as_tag_id") DO NOTHING`,
		}, []string{
			`UPDATE "as_items" SET "as_owner_id" = ? WHERE "as_owner_id" = ? AND "id" NOT IN (?)`,
			`UPDATE "as_items" SET "as_owner_id" = ? WHERE ("as_owner_id" IS NULL OR "as_owner_id" <> ?) AND "id" IN (?)`,
		}, []string{
			`UPDATE "re_notes" SET "owner_id" = ?, "owner_type" = ? WHERE "owner_id" = ? AND "owner_type" = ? AND "id" NOT IN (?)`,
			`UPDATE "re_notes" SET "owner_id" = ?, "owner_type" = ? WHERE ("owner_id" IS NULL OR "owner_id" <> ? OR "owner_type" IS NULL OR "owner_type" <> ?) AND "id" IN (?)`,
		}},
		{sqlgen.Postgres, []string{
			`SELECT "as_tag_id" FROM "as_owner_tags" WHERE "as_owner_id" = $1 AND "as_tag_id" IS NOT NULL FOR UPDATE`,
			`SELECT 1 FROM "as_owner_tags" WHERE "as_owner_id" = $1 LIMIT 1`, // nothing was locked
			`DELETE FROM "as_owner_tags" WHERE "as_owner_id" = $1 AND "as_tag_id" NOT IN ($2, $3)`,
			`INSERT INTO "as_owner_tags" ("as_owner_id", "as_tag_id") VALUES ($1, $2), ($3, $4) ON CONFLICT ("as_owner_id", "as_tag_id") DO NOTHING`,
		}, []string{
			`SELECT 1 FROM "as_items" WHERE "as_owner_id" = $1 LIMIT 1 FOR UPDATE`,
			`SELECT 1 FROM "as_items" WHERE "as_owner_id" = $1 LIMIT 1`,
			`UPDATE "as_items" SET "as_owner_id" = $1 WHERE "as_owner_id" = $2 AND "id" NOT IN ($3)`,
			`UPDATE "as_items" SET "as_owner_id" = $1 WHERE ("as_owner_id" IS NULL OR "as_owner_id" <> $2) AND "id" IN ($3)`,
		}, nil},
		{sqlgen.MSSQL, []string{
			`SELECT [as_tag_id] FROM [as_owner_tags] WITH (UPDLOCK, ROWLOCK) WHERE [as_owner_id] = @p1 AND [as_tag_id] IS NOT NULL`,
			`SELECT 1 FROM [as_owner_tags] WHERE [as_owner_id] = @p1 ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY`,
			`DELETE FROM [as_owner_tags] WHERE [as_owner_id] = @p1 AND [as_tag_id] NOT IN (@p2, @p3)`,
			`MERGE `, `MERGE `,
		}, nil, nil},
	} {
		t.Run(c.d.Name(), func(t *testing.T) {
			check := func(what string, want []string, run func(*recordSession) error) {
				t.Helper()
				if want == nil {
					return
				}
				rec := &recordSession{d: c.d}
				if err := run(rec); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if !slices.EqualFunc(rec.stmts, want, strings.HasPrefix) {
					t.Errorf("%s ran\n%s\nwant\n%s", what, strings.Join(rec.stmts, "\n"), strings.Join(want, "\n"))
				}
			}
			check("many-to-many", c.tags, func(rec *recordSession) error {
				a, err := AssociationOf[asOwner, asTag](rec, &asOwner{ID: 1}, "Tags")
				if err != nil {
					return err
				}
				return a.Replace(ctx, &asTag{ID: 5}, &asTag{ID: 6})
			})
			check("has-many", c.items, func(rec *recordSession) error {
				a, err := AssociationOf[asOwner, asItem](rec, &asOwner{ID: 1}, "Items")
				if err != nil {
					return err
				}
				return a.Replace(ctx, &asItem{ID: 5})
			})
			check("polymorphic", c.poly, func(rec *recordSession) error {
				a, err := AssociationOf[reOwner, reNote](rec, &reOwner{ID: 1}, "Notes")
				if err != nil {
					return err
				}
				return a.Replace(ctx, &reNote{ID: 5})
			})
		})
	}
}

type (
	fkKey    int64
	fkString string
)

// assignKey stores a key in a field of another type that can hold it, and
// reports one that cannot.
func TestAssignKey(t *testing.T) {
	seven := int64(7)
	for _, c := range []struct {
		key  any
		dst  any // pointer to the field
		want any
	}{
		{seven, new(int64), seven},
		{seven, new(*int64), &seven},
		{seven, new(sql.NullInt64), sql.NullInt64{Int64: 7, Valid: true}},
		{seven, new(*sql.NullInt64), &sql.NullInt64{Int64: 7, Valid: true}},
		{seven, new(sql.Null[int64]), sql.Null[int64]{V: 7, Valid: true}},
		{seven, new(sql.Null[int32]), sql.Null[int32]{V: 7, Valid: true}},
		{seven, new(int32), int32(7)},
		{seven, new(uint), uint(7)},
		{seven, new(fkKey), fkKey(7)},
		{seven, new(any), any(seven)},
		{uint(7), new(int64), seven},
		{fkKey(7), new(*int64), &seven},
		{sql.NullInt64{Int64: 7, Valid: true}, new(int64), seven},
		{"u", new(sql.NullString), sql.NullString{String: "u", Valid: true}},
		{"u", new(fkString), fkString("u")},
		{fkString("u"), new(string), "u"},
	} {
		dst := reflect.ValueOf(c.dst).Elem()
		if err := assignKey(dst, reflect.ValueOf(c.key), false); err != nil {
			t.Errorf("%T into %s: %v", c.key, dst.Type(), err)
		} else if !reflect.DeepEqual(dst.Interface(), c.want) {
			t.Errorf("%T into %s = %#v, want %#v", c.key, dst.Type(), dst.Interface(), c.want)
		}
	}
	for _, c := range []struct{ key, dst any }{
		{int64(300), new(int8)},
		{int64(-1), new(uint)},
		{int64(300), new(uint8)},
		{seven, new(string)},
		{"u", new(int64)},
		{"u", new(sql.NullInt64)},
		{seven, new(struct{ A int })},
	} {
		dst := reflect.ValueOf(c.dst).Elem()
		if err := assignKey(dst, reflect.ValueOf(c.key), false); err == nil {
			t.Errorf("%v into %s: no error, stored %v", c.key, dst.Type(), dst.Interface())
		}
	}
}

type fkOwner struct {
	ID      int64
	Pointer []fkPointer
	Text    []fkText
	Poly    []fkPoly `orm:"polymorphic:Owner"`
}

type fkPointer struct {
	ID        int64
	FkOwnerID *int64
}

type fkText struct {
	ID        int64
	FkOwnerID string
}

type fkPoly struct {
	ID        int64
	OwnerID   sql.NullInt64
	OwnerType sql.NullString
}

// Attach leaves each target holding the key it wrote, whatever type the
// foreign-key field has; a field that cannot hold it is an error, and nothing
// is written.
func TestAssociationAppendSetsForeignKey(t *testing.T) {
	ctx := context.Background()
	rec := &recordSession{d: sqlgen.SQLite}
	owner := &fkOwner{ID: 7}

	pointers, err := AssociationOf[fkOwner, fkPointer](rec, owner, "Pointer")
	if err != nil {
		t.Fatal(err)
	}
	a, b := &fkPointer{ID: 1}, &fkPointer{ID: 2}
	if err := pointers.Attach(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if a.FkOwnerID == nil || *a.FkOwnerID != 7 || b.FkOwnerID == nil || *b.FkOwnerID != 7 {
		t.Errorf("after Attach: %v and %v, want 7 in both", a.FkOwnerID, b.FkOwnerID)
	}
	if a.FkOwnerID == b.FkOwnerID {
		t.Error("the foreign-key pointer is shared")
	}
	if err := pointers.Detach(ctx, a); err != nil {
		t.Fatal(err)
	}
	if a.FkOwnerID != nil {
		t.Errorf("after Delete: %v, want nil", *a.FkOwnerID)
	}

	polys, err := AssociationOf[fkOwner, fkPoly](rec, owner, "Poly")
	if err != nil {
		t.Fatal(err)
	}
	p := &fkPoly{ID: 1}
	if err := polys.Attach(ctx, p); err != nil {
		t.Fatal(err)
	}
	if p.OwnerID.Int64 != 7 || !p.OwnerID.Valid || p.OwnerType.String == "" || !p.OwnerType.Valid {
		t.Errorf("after a polymorphic Attach: %+v", p)
	}

	rec.stmts = nil
	texts, err := AssociationOf[fkOwner, fkText](rec, owner, "Text")
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(context.Context, ...*fkText) error{"Attach": texts.Attach, "Replace": texts.Replace} {
		err := run(ctx, &fkText{ID: 1})
		if err == nil || !strings.HasPrefix(err.Error(), "orm: "+name+" on fkOwner.Text: ") || !strings.Contains(err.Error(), "FkOwnerID") {
			t.Errorf("%s: err = %v, want an error naming the association and field FkOwnerID", name, err)
		}
	}
	if len(rec.stmts) != 0 {
		t.Errorf("statements ran: %q", rec.stmts)
	}
}
