package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
)

type aljWord struct {
	ID    int64
	Lines []aljLine `orm:"m2m:alj_links"`
}

func (aljWord) TableName() string { return "alj_words" }

type aljLine struct {
	ID    int64
	Words []aljWord `orm:"m2m:alj_links"`
}

func (aljLine) TableName() string { return "j" }

// TestManyToManyTargetNamedAsTheJoin: the alias the join table has in a load is no obstacle
// to a target table of that name.
func TestManyToManyTargetNamedAsTheJoin(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"alj_links", "alj_words", "j"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{aljWord{}, aljLine{}}); err != nil {
				t.Fatal(err)
			}
			word := aljWord{Lines: make([]aljLine, 2)}
			if err := orm.NewRepo[aljWord](b.db).CreateWithRelations(ctx, &word); err != nil {
				t.Fatal(err)
			}
			got, err := orm.NewRepo[aljWord](b.db).Preload("Lines.Words", orm.LoadWhere("alj_words.id > ?", 0)).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || len(got[0].Lines) != 2 || len(got[0].Lines[1].Words) != 1 {
				t.Errorf("loaded %+v, want one word with two lines", got)
			}
			lines, err := orm.AssociationOf[aljWord, aljLine](b.db, &word, "Lines")
			if err != nil {
				t.Fatal(err)
			}
			if n, err := lines.Count(ctx); err != nil || n != 2 {
				t.Errorf("count %d, %v, want 2", n, err)
			}
		})
	}
}
