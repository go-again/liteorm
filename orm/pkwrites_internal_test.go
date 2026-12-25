package orm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

type pkSoftPair struct {
	Tenant    int64      `orm:"tenant,pk"`
	Code      string     `orm:"code,pk"`
	Name      string     `orm:"name"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

func (pkSoftPair) TableName() string { return "pk_soft_pairs" }

// stmtLine renders a recorded statement and its arguments, with a set time
// argument shown as <now> and a nil *time.Time as <nil>.
func stmtLine(q string, args []any) string {
	shown := make([]string, len(args))
	for i, a := range args {
		switch a := a.(type) {
		case time.Time:
			shown[i] = "<now>"
		case *time.Time:
			shown[i] = "<nil>"
			if a != nil {
				shown[i] = "<now>"
			}
		default:
			shown[i] = fmt.Sprint(a)
		}
	}
	return q + " [" + strings.Join(shown, " ") + "]"
}

// TestKeyedWriteStatements pins the SQL and bound arguments of the keyed Repo
// verbs on every dialect, for a single key and a composite soft-delete key.
func TestKeyedWriteStatements(t *testing.T) {
	ctx := context.Background()
	want := map[string][]string{
		"sqlite": {
			`SELECT "wr_softs"."id", "wr_softs"."name", "wr_softs"."deleted_at" FROM "wr_softs" WHERE ("deleted_at" IS NULL) AND ("id" = ?) LIMIT 1 [7]`,
			`UPDATE "wr_softs" SET "name" = ?, "deleted_at" = ? WHERE "id" = ? AND "deleted_at" IS NULL [n <nil> 7]`,
			`UPDATE "wr_softs" SET "deleted_at" = ? WHERE "id" = ? AND "deleted_at" IS NULL [<now> 7]`,
			`DELETE FROM "wr_softs" WHERE "id" = ? [7]`,
			`UPDATE "wr_softs" SET "deleted_at" = ? WHERE "id" = ? [<nil> 7]`,
			`SELECT "pk_soft_pairs"."tenant", "pk_soft_pairs"."code", "pk_soft_pairs"."name", "pk_soft_pairs"."deleted_at" FROM "pk_soft_pairs" WHERE ("deleted_at" IS NULL) AND ("tenant" = ?) AND ("code" = ?) LIMIT 1 [1 c]`,
			`SELECT 1 FROM "pk_soft_pairs" WHERE ("tenant" = ?) AND ("code" = ?) LIMIT 1 [1 c]`,
			`INSERT INTO "pk_soft_pairs" ("tenant", "code", "name", "deleted_at") VALUES (?, ?, ?, ?) [1 c n <nil>]`,
			`UPDATE "pk_soft_pairs" SET "deleted_at" = ? WHERE "tenant" = ? AND "code" = ? AND "deleted_at" IS NULL [<now> 1 c]`,
			`DELETE FROM "pk_soft_pairs" WHERE "tenant" = ? AND "code" = ? [1 c]`,
		},
		"postgres": {
			`SELECT "wr_softs"."id", "wr_softs"."name", "wr_softs"."deleted_at" FROM "wr_softs" WHERE ("deleted_at" IS NULL) AND ("id" = $1) LIMIT 1 [7]`,
			`UPDATE "wr_softs" SET "name" = $1, "deleted_at" = $2 WHERE "id" = $3 AND "deleted_at" IS NULL [n <nil> 7]`,
			`UPDATE "wr_softs" SET "deleted_at" = $1 WHERE "id" = $2 AND "deleted_at" IS NULL [<now> 7]`,
			`DELETE FROM "wr_softs" WHERE "id" = $1 [7]`,
			`UPDATE "wr_softs" SET "deleted_at" = $1 WHERE "id" = $2 [<nil> 7]`,
			`SELECT "pk_soft_pairs"."tenant", "pk_soft_pairs"."code", "pk_soft_pairs"."name", "pk_soft_pairs"."deleted_at" FROM "pk_soft_pairs" WHERE ("deleted_at" IS NULL) AND ("tenant" = $1) AND ("code" = $2) LIMIT 1 [1 c]`,
			`SELECT 1 FROM "pk_soft_pairs" WHERE ("tenant" = $1) AND ("code" = $2) LIMIT 1 [1 c]`,
			`INSERT INTO "pk_soft_pairs" ("tenant", "code", "name", "deleted_at") VALUES ($1, $2, $3, $4) [1 c n <nil>]`,
			`UPDATE "pk_soft_pairs" SET "deleted_at" = $1 WHERE "tenant" = $2 AND "code" = $3 AND "deleted_at" IS NULL [<now> 1 c]`,
			`DELETE FROM "pk_soft_pairs" WHERE "tenant" = $1 AND "code" = $2 [1 c]`,
		},
		"mysql": {
			"SELECT `wr_softs`.`id`, `wr_softs`.`name`, `wr_softs`.`deleted_at` FROM `wr_softs` WHERE (`deleted_at` IS NULL) AND (`id` = ?) LIMIT 1 [7]",
			"UPDATE `wr_softs` SET `name` = ?, `deleted_at` = ? WHERE `id` = ? AND `deleted_at` IS NULL [n <nil> 7]",
			"UPDATE `wr_softs` SET `deleted_at` = ? WHERE `id` = ? AND `deleted_at` IS NULL [<now> 7]",
			"DELETE FROM `wr_softs` WHERE `id` = ? [7]",
			"UPDATE `wr_softs` SET `deleted_at` = ? WHERE `id` = ? [<nil> 7]",
			"SELECT `pk_soft_pairs`.`tenant`, `pk_soft_pairs`.`code`, `pk_soft_pairs`.`name`, `pk_soft_pairs`.`deleted_at` FROM `pk_soft_pairs` WHERE (`deleted_at` IS NULL) AND (`tenant` = ?) AND (`code` = ?) LIMIT 1 [1 c]",
			"SELECT 1 FROM `pk_soft_pairs` WHERE (`tenant` = ?) AND (`code` = ?) LIMIT 1 [1 c]",
			"INSERT INTO `pk_soft_pairs` (`tenant`, `code`, `name`, `deleted_at`) VALUES (?, ?, ?, ?) [1 c n <nil>]",
			"UPDATE `pk_soft_pairs` SET `deleted_at` = ? WHERE `tenant` = ? AND `code` = ? AND `deleted_at` IS NULL [<now> 1 c]",
			"DELETE FROM `pk_soft_pairs` WHERE `tenant` = ? AND `code` = ? [1 c]",
		},
		"mssql": {
			`SELECT [wr_softs].[id], [wr_softs].[name], [wr_softs].[deleted_at] FROM [wr_softs] WHERE ([deleted_at] IS NULL) AND ([id] = @p1) ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY [7]`,
			`UPDATE [wr_softs] SET [name] = @p1, [deleted_at] = @p2 WHERE [id] = @p3 AND [deleted_at] IS NULL [n <nil> 7]`,
			`UPDATE [wr_softs] SET [deleted_at] = @p1 WHERE [id] = @p2 AND [deleted_at] IS NULL [<now> 7]`,
			`DELETE FROM [wr_softs] WHERE [id] = @p1 [7]`,
			`UPDATE [wr_softs] SET [deleted_at] = @p1 WHERE [id] = @p2 [<nil> 7]`,
			`SELECT [pk_soft_pairs].[tenant], [pk_soft_pairs].[code], [pk_soft_pairs].[name], [pk_soft_pairs].[deleted_at] FROM [pk_soft_pairs] WHERE ([deleted_at] IS NULL) AND ([tenant] = @p1) AND ([code] = @p2) ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY [1 c]`,
			`SELECT 1 FROM [pk_soft_pairs] WHERE ([tenant] = @p1) AND ([code] = @p2) ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY [1 c]`,
			`INSERT INTO [pk_soft_pairs] ([tenant], [code], [name], [deleted_at]) VALUES (@p1, @p2, @p3, @p4) [1 c n <nil>]`,
			`UPDATE [pk_soft_pairs] SET [deleted_at] = @p1 WHERE [tenant] = @p2 AND [code] = @p3 AND [deleted_at] IS NULL [<now> 1 c]`,
			`DELETE FROM [pk_soft_pairs] WHERE [tenant] = @p1 AND [code] = @p2 [1 c]`,
		},
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		t.Run(d.Name(), func(t *testing.T) {
			rec := &recordSession{d: d}
			one := NewRepo[wrSoft](rec)
			_, _ = one.Get(ctx, int64(7))
			_ = one.Update(ctx, &wrSoft{ID: 7, Name: "n"})
			_ = one.Delete(ctx, &wrSoft{ID: 7})
			_ = one.ForceDelete(ctx, &wrSoft{ID: 7})
			_ = one.Restore(ctx, &wrSoft{ID: 7})
			pair := NewRepo[pkSoftPair](rec)
			_, _ = pair.Get(ctx, int64(1), "c")
			_ = pair.Save(ctx, &pkSoftPair{Tenant: 1, Code: "c", Name: "n"}) // probe finds no row, so Create
			_ = pair.Delete(ctx, &pkSoftPair{Tenant: 1, Code: "c"})
			_ = pair.ForceDelete(ctx, &pkSoftPair{Tenant: 1, Code: "c"})
			var got []string
			for i, q := range rec.stmts {
				got = append(got, stmtLine(q, typedarg.Plain(rec.args[i])))
			}
			if w := want[d.Name()]; strings.Join(got, "\n") != strings.Join(w, "\n") {
				t.Errorf("statements:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(w, "\n"))
			}
		})
	}
}

type wrNoKeySoft struct {
	Name      string
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

func (wrNoKeySoft) TableName() string { return "wr_no_key_softs" }

// A keyed verb on a model without a primary key is one error naming the verb and
// the type, and runs nothing; a verb that needs a single-column key says so for
// a composite key.
func TestKeyedVerbsNeedAKey(t *testing.T) {
	ctx := context.Background()
	rec := &recordSession{d: sqlgen.SQLite}
	none := NewRepo[wrNoKeySoft](rec)
	pair := NewRepo[pkSoftPair](rec)
	_, getErr := none.Get(ctx, 1)
	_, byKeysErr := none.GetByKeys(ctx, 1)
	_, pairByKeysErr := pair.GetByKeys(ctx, 1)
	noop := func([]wrNoKeySoft) error { return nil }
	noopPair := func([]pkSoftPair) error { return nil }
	cases := []struct {
		err  error
		want string
	}{
		{getErr, "orm: Get: type orm.wrNoKeySoft has no primary key"},
		{none.Update(ctx, &wrNoKeySoft{}), "orm: Update: type orm.wrNoKeySoft has no primary key"},
		{none.Updates(ctx, &wrNoKeySoft{}), "orm: Updates: type orm.wrNoKeySoft has no primary key"},
		{none.Delete(ctx, &wrNoKeySoft{}), "orm: Delete: type orm.wrNoKeySoft has no primary key"},
		{none.ForceDelete(ctx, &wrNoKeySoft{}), "orm: ForceDelete: type orm.wrNoKeySoft has no primary key"},
		{none.Restore(ctx, &wrNoKeySoft{}), "orm: Restore: type orm.wrNoKeySoft has no primary key"},
		{byKeysErr, "orm: GetByKeys: type orm.wrNoKeySoft has no primary key"},
		{none.FindInBatches(ctx, 10, noop), "orm: FindInBatches: type orm.wrNoKeySoft has no primary key"},
		{pairByKeysErr, "orm: GetByKeys: type orm.pkSoftPair has a composite primary key; a single-column one is required"},
		{pair.FindInBatches(ctx, 10, noopPair), "orm: FindInBatches: type orm.pkSoftPair has a composite primary key; a single-column one is required"},
	}
	for _, c := range cases {
		if c.err == nil || c.err.Error() != c.want {
			t.Errorf("err = %v, want %q", c.err, c.want)
		}
	}
	if len(rec.stmts) != 0 {
		t.Errorf("statements ran: %q", rec.stmts)
	}
}

type relNoKeyOwner struct {
	Name  string
	Items []relNoKeyItem
}

type relNoKeyItem struct {
	ID              int64
	RelNoKeyOwnerID int64
}

type relPairOwner struct {
	A     int64          `orm:"a,pk"`
	B     int64          `orm:"b,pk"`
	Items []relNoKeyItem `orm:"m2m:rel_pair_items"`
}

type relKeylessTarget struct {
	Name string
}

type relToKeyless struct {
	ID                 int64
	RelKeylessTargetID int64
	Target             relKeylessTarget
}

type relM2MKeyless struct {
	ID      int64
	Targets []relKeylessTarget `orm:"m2m:rel_m2m_keyless"`
}

type assocKeylessOwner struct {
	ID    int64
	Items []assocKeylessItem
}

type assocKeylessItem struct {
	AssocKeylessOwnerID int64
}

// A relation whose owner or target lacks the single-column primary key it
// joins on is a schema error naming the relation and the type.
func TestRelationsNeedASingleKey(t *testing.T) {
	cases := []struct {
		err  func() error
		want string
	}{
		{func() error { _, err := SchemaOf[relNoKeyOwner](); return err }, "orm: relNoKeyOwner.Items (has-many relNoKeyItem): type orm.relNoKeyOwner has no primary key"},
		{func() error { _, err := SchemaOf[relPairOwner](); return err }, "orm: relPairOwner.Items (many-to-many relNoKeyItem): type orm.relPairOwner has a composite primary key; a single-column one is required"},
		{func() error { _, err := SchemaOf[relToKeyless](); return err }, "orm: relToKeyless.Target (belongs-to relKeylessTarget): type orm.relKeylessTarget has no primary key"},
		{func() error { _, err := SchemaOf[relM2MKeyless](); return err }, "orm: relM2MKeyless.Targets (many-to-many relKeylessTarget): type orm.relKeylessTarget has no primary key"},
	}
	for _, c := range cases {
		if err := c.err(); err == nil || err.Error() != c.want {
			t.Errorf("err = %v, want %q", err, c.want)
		}
	}

	rec := &recordSession{d: sqlgen.SQLite}
	a, err := Assoc[assocKeylessOwner, assocKeylessItem](rec, "Items", &assocKeylessOwner{ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := "orm: Append on assocKeylessOwner.Items: type orm.assocKeylessItem has no primary key"
	if err := a.Append(context.Background(), &assocKeylessItem{}); err == nil || err.Error() != want {
		t.Errorf("Append err = %v, want %q", err, want)
	}
	want = "orm: Delete on assocKeylessOwner.Items: type orm.assocKeylessItem has no primary key"
	if err := a.Delete(context.Background(), &assocKeylessItem{}); err == nil || err.Error() != want {
		t.Errorf("Delete err = %v, want %q", err, want)
	}
}
