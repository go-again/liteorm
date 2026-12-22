package sqlite_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/codec"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type tagged struct {
	ID    int64
	Label string `orm:"label,codec:replaceable"`
}

func (tagged) TableName() string { return "tagged" }

// prefixing stores a string behind a marker, in a column of the stored type.
func prefixing[S string | []byte](marker string) codec.Codec {
	return codec.Func(
		func(v string) (S, error) { return S(marker + v), nil },
		func(s S) (string, error) { return strings.TrimPrefix(string(s), marker), nil },
	)
}

// TestCodecRegister_ReplacesUsedCodec: registering a name again replaces the
// codec for models already in use, on both front-ends and in the column type
// AutoMigrate picks, including through a repository made before.
func TestCodecRegister_ReplacesUsedCodec(t *testing.T) {
	ctx := context.Background()
	db := openMemory(t)
	codec.Register("replaceable", prefixing[string]("v1:"))
	if err := orm.AutoMigrate[tagged](ctx, db); err != nil {
		t.Fatal(err)
	}
	ormRepo, queryRepo := orm.NewRepo[tagged](db), query.NewRepo[tagged](db)
	stored := func(id int64) string {
		t.Helper()
		rows, err := db.QueryContext(ctx, "SELECT CAST(label AS TEXT) FROM tagged WHERE id = ?", id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var s string
		if !rows.Next() {
			t.Fatalf("no row %d", id)
		}
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := &tagged{Label: "a"}
	if err := ormRepo.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	if got := stored(first.ID); got != "v1:a" {
		t.Fatalf("stored %q, want v1:a", got)
	}

	codec.Register("replaceable", prefixing[[]byte]("v2:"))
	viaORM, viaQuery := &tagged{Label: "b"}, &tagged{Label: "c"}
	if err := ormRepo.Create(ctx, viaORM); err != nil {
		t.Fatal(err)
	}
	if err := queryRepo.Insert(ctx, viaQuery); err != nil {
		t.Fatal(err)
	}
	for _, row := range []*tagged{viaORM, viaQuery} {
		if got, want := stored(row.ID), "v2:"+row.Label; got != want {
			t.Errorf("after replacing the codec: stored %q, want %q", got, want)
		}
		if got, err := ormRepo.Get(ctx, row.ID); err != nil || got.Label != row.Label {
			t.Errorf("read back %q, %v; want %q", got.Label, err, row.Label)
		}
	}
	fresh := openMemory(t)
	if err := orm.AutoMigrate[tagged](ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, ctx, fresh, "pragma_table_info('tagged') WHERE name = 'label' AND type = 'BLOB'"); n != 1 {
		t.Error("a table migrated after replacing the codec does not use its storage kind")
	}
}
