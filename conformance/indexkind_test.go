package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

type (
	// ikdText declares a plain index on ikd_item.body.
	ikdText struct {
		ID   int64
		Body string `gorm:"type:varchar(100);index:ikd_item_key"`
	}
	// ikdDoc declares a plain index on ikd_item.doc, a jsonb column.
	ikdDoc struct {
		ID  int64
		Doc string `gorm:"type:jsonb;index:ikd_item_key"`
	}
	// ikdSpan declares a plain index on ikd_item.span, an int8range column.
	ikdSpan struct {
		ID   int64
		Span string `gorm:"type:int8range;index:ikd_item_key"`
	}
)

func (ikdText) TableName() string { return "ikd_item" }
func (ikdDoc) TableName() string  { return "ikd_item" }
func (ikdSpan) TableName() string { return "ikd_item" }

// ikdModel is the model of one case of TestIndexOfAnotherKind: Diff, AutoMigrate
// and GenerateMigration for ikdText or ikdDoc.
type ikdModel struct {
	diff     func(ctx context.Context, sess liteorm.Session) (orm.Changes, error)
	migrate  func(ctx context.Context, sess liteorm.Session, opts ...orm.MigrateOption) error
	generate func(ctx context.Context, sess liteorm.Session) (string, string, error)
}

func ikdModelOf[T any]() ikdModel {
	return ikdModel{orm.Diff[T], orm.AutoMigrate[T], orm.GenerateMigration[T]}
}

// TestIndexOfAnotherKind: a live index of another kind than a plain CREATE INDEX
// builds (a Postgres hash, GiST, GIN or BRIN index, a MySQL FULLTEXT index) never stands
// in for a model index on its columns: the model's index is created beside it and
// the live one is reported for review. Under the model index's name it is reported
// as changed and stays: nothing can be created under its name, and replacing it is
// refused, since nothing could restore it. The index a plain CREATE INDEX builds on
// a MEMORY table, a hash index, stands in.
func TestIndexOfAnotherKind(t *testing.T) {
	ctx := context.Background()
	text, doc, span := ikdModelOf[ikdText](), ikdModelOf[ikdDoc](), ikdModelOf[ikdSpan]()
	const textTable = "CREATE TABLE ikd_item (id BIGINT NOT NULL PRIMARY KEY, body VARCHAR(100))"
	for _, b := range liveBackends(t) {
		db, has := b.db, b.db.Dialect().Features().Has
		rules := sqlgen.SchemaRules(b.db.Dialect())
		postgres := has(dialect.FeatNullsSortHigh | dialect.FeatNullsOrder)
		mysql := rules.AlterTableIndexes
		for _, c := range []struct {
			name  string
			runs  bool
			table string
			live  string // creates the live index, named by the %s
			model ikdModel
			// lost is the property a refused replacement names; "" for an index that
			// stands in for the model's.
			lost string
		}{
			{"Hash", postgres, textTable, "CREATE INDEX %s ON ikd_item USING hash (body)", text, "hash access method"},
			{"BRIN", postgres, textTable, "CREATE INDEX %s ON ikd_item USING brin (body)", text, "brin access method"},
			{"GiST", postgres, "CREATE TABLE ikd_item (id BIGINT NOT NULL PRIMARY KEY, span INT8RANGE)", "CREATE INDEX %s ON ikd_item USING gist (span)", span, "gist access method"},
			{"GIN", postgres, "CREATE TABLE ikd_item (id BIGINT NOT NULL PRIMARY KEY, doc JSONB)", "CREATE INDEX %s ON ikd_item USING gin (doc)", doc, "gin access method"},
			{"FullText", mysql, textTable, "CREATE FULLTEXT INDEX %s ON ikd_item (body)", text, "FULLTEXT index type"},
			{"MemoryHash", mysql, textTable + " ENGINE=MEMORY", "CREATE INDEX %s ON ikd_item (body)", text, ""},
		} {
			if !c.runs {
				continue
			}
			setup := func(t *testing.T, name string) {
				dropTables(t, db, "ikd_item")
				t.Cleanup(func() { dropTables(t, db, "ikd_item") })
				execAll(t, db, c.table, strings.Replace(c.live, "%s", name, 1))
			}
			t.Run(string(b.id)+"/"+c.name+"/OtherName", func(t *testing.T) {
				setup(t, "ikd_item_live")
				ch, err := c.model.diff(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				if c.lost == "" {
					if !ch.Empty() {
						t.Errorf("Diff = %+v; want the live index to stand in for the model's", ch)
					}
					return
				}
				if len(ch.AddedIndexes) != 1 || len(ch.ChangedIndexes) > 0 || !removedIndex(ch, "ikd_item_live") {
					t.Fatalf("Diff = %+v; want ikd_item_key added and ikd_item_live removed", ch)
				}
				if err := c.model.migrate(ctx, db); err != nil {
					t.Fatal(err)
				}
				live := indexNames(t, db, "ikd_item")
				if _, ok := live["ikd_item_live"]; !ok || !slices.Equal(live["ikd_item_key"].Columns, live["ikd_item_live"].Columns) {
					t.Errorf("indexes after AutoMigrate = %+v; want ikd_item_key beside ikd_item_live", live)
				}
				if ch, err := c.model.diff(ctx, db); err != nil || len(ch.AddedIndexes) > 0 || len(ch.ChangedIndexes) > 0 || !removedIndex(ch, "ikd_item_live") {
					t.Errorf("Diff after AutoMigrate = %+v, %v; want only ikd_item_live removed", ch, err)
				}
			})
			if c.lost == "" {
				continue
			}
			t.Run(string(b.id)+"/"+c.name+"/SameName", func(t *testing.T) {
				setup(t, "ikd_item_key")
				ch, err := c.model.diff(ctx, db)
				if err != nil || len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "ikd_item_key" || len(ch.AddedIndexes) > 0 || len(ch.RemovedIndexes) > 0 {
					t.Fatalf("Diff = %+v, %v; want ikd_item_key changed and nothing added", ch, err)
				}
				if d := ch.ChangedIndexes[0].Difference; !strings.Contains(d, "kind: live another than CREATE INDEX builds ("+c.lost) {
					t.Errorf("Difference = %q, want the kind of index", d)
				}
				before := indexKeyRows(t, db, "ikd_item")
				if err := c.model.migrate(ctx, db); err != nil {
					t.Errorf("AutoMigrate = %v, want the changed index left in place", err)
				}
				if err := c.model.migrate(ctx, db, orm.WithReplaceChangedIndexes()); err == nil || !strings.Contains(err.Error(), c.lost) {
					t.Errorf("replacing it = %v, want an error naming the %s", err, c.lost)
				}
				if after := indexKeyRows(t, db, "ikd_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("the refused calls changed the index: %v -> %v", before, after)
				}
				if up, _, err := c.model.generate(ctx, db); err != nil || !strings.Contains(up, c.lost) {
					t.Errorf("GenerateMigration = %q, %v; want the replacement commented out, naming the %s", up, err, c.lost)
				}
			})
		}
	}
}
