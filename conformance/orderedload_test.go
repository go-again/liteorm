package conformance_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type olFlag struct {
	ID       int64
	Segments []olSegment `orm:"fk:flag_id"`
	Tags     []*olTag    `orm:"m2m:ol_flag_tags,joinForeignKey:flag_id,joinReferences:tag_id"`
}

type olSegment struct {
	ID        int64
	FlagID    int64      `orm:"flag_id"`
	Rank      int        `orm:"rnk"`
	Parts     []olPart   `orm:"fk:segment_id"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

type olPart struct {
	ID        int64
	SegmentID int64  `orm:"segment_id"`
	Rank      int    `orm:"rnk"`
	Name      string `orm:"name,size:20"`
}

type olTag struct {
	ID        int64
	Value     string     `orm:"value,size:20"`
	Rank      int        `orm:"rnk"`
	Flags     []olFlag   `orm:"m2m:ol_flag_tags,joinForeignKey:tag_id,joinReferences:flag_id"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (olFlag) TableName() string    { return "ol_flags" }
func (olSegment) TableName() string { return "ol_segments" }
func (olPart) TableName() string    { return "ol_parts" }
func (olTag) TableName() string     { return "ol_tags" }

// String is the flag's relations in the order of the slices: its tags, then the rank and
// parts of each segment.
func (f olFlag) String() string {
	var b strings.Builder
	for _, t := range f.Tags {
		b.WriteString(t.Value)
	}
	for _, s := range f.Segments {
		fmt.Fprintf(&b, " %d:", s.Rank)
		for _, p := range s.Parts {
			b.WriteString(p.Name)
		}
	}
	return b.String()
}

// TestOrderedLoads: a load orders and filters the rows of every kind of relation, and a
// path those of its last level, each level with its own options and in one query.
func TestOrderedLoads(t *testing.T) {
	ctx := context.Background()
	tables := []string{"ol_flag_tags", "ol_tags", "ol_parts", "ol_segments", "ol_flags"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{olFlag{}, olSegment{}, olPart{}, olTag{}}); err != nil {
				t.Fatal(err)
			}
			part := func(name string, rank int) olPart { return olPart{Name: name, Rank: rank} }
			tags := []*olTag{{Value: "c", Rank: 1}, {Value: "a", Rank: 2}, {Value: "b", Rank: 3}}
			now := time.Now()
			first := olFlag{
				Tags: append(slices.Clone(tags), &olTag{Value: "x", Rank: 9, DeletedAt: &now}),
				Segments: []olSegment{
					{Rank: 2, Parts: []olPart{part("q", 3), part("p", 1), part("r", 2)}},
					{Rank: 1, Parts: []olPart{part("t", 2), part("s", 1)}},
					{Rank: 0, DeletedAt: &now, Parts: []olPart{part("z", 1)}},
				},
			}
			flags := orm.NewRepo[olFlag](b.db)
			if err := flags.CreateWithRelations(ctx, &first); err != nil {
				t.Fatal(err)
			}
			second := olFlag{Tags: []*olTag{tags[2], tags[0]}, Segments: []olSegment{{Rank: 5}, {Rank: 4}}}
			if err := flags.CreateWithRelations(ctx, &second); err != nil {
				t.Fatal(err)
			}
			byRank, byID := orm.LoadOrderBy(query.Asc(query.Col[int]("rnk"))), orm.LoadOrderBy(query.Asc(query.Col[int64]("id")))

			for _, c := range []struct {
				name    string
				load    func(sess liteorm.Session, fs []olFlag) error
				want    [2]string
				queries int
			}{
				{"many-to-many order", func(sess liteorm.Session, fs []olFlag) error {
					return orm.Load[olFlag, olTag](ctx, sess, fs, "Tags", orm.LoadOrderBy(query.Desc(query.Col[string]("value"))))
				}, [2]string{"cba", "cb"}, 1},
				{"many-to-many filter", func(sess liteorm.Session, fs []olFlag) error {
					return orm.Load[olFlag, olTag](ctx, sess, fs, "Tags", orm.LoadWhere("rnk < ?", 3), orm.LoadWhere("ol_tags.value IN ?", []string{"a", "b", "c"}), orm.LoadOrderBy(query.Desc(query.Col[int]("rnk")), query.RawOrderTerm("ol_tags.id")))
				}, [2]string{"ac", "c"}, 1},
				{"many-to-many with deleted rows", func(sess liteorm.Session, fs []olFlag) error {
					return orm.Load[olFlag, olTag](ctx, sess, fs, "Tags", orm.LoadIncludeDeleted(), orm.LoadOrderBy(query.Asc(query.Col[string]("value"))))
				}, [2]string{"abcx", "bc"}, 1},
				{"path, last level only", func(sess liteorm.Session, fs []olFlag) error {
					if err := orm.LoadPath(ctx, sess, fs, "Segments.Parts", orm.LoadOrderBy(query.Asc(query.Col[string]("name")))); err != nil {
						return err
					}
					for _, f := range fs { // the segments come in no order
						slices.SortFunc(f.Segments, func(a, b olSegment) int { return int(a.ID - b.ID) })
					}
					return nil
				}, [2]string{" 2:pqr 1:st", " 5: 4:"}, 2},
				{"path filter", func(sess liteorm.Session, fs []olFlag) error {
					return orm.NewPreloader[olFlag](sess).
						With("Segments.Parts", orm.LoadWhere("rnk > ?", 1), byRank).
						With("Segments", byRank).
						With("Tags", orm.LoadWhere("value <> ?", "a"), orm.LoadOrderBy(query.Asc(query.Col[string]("value")))).
						Load(ctx, fs)
				}, [2]string{"bc 1:t 2:rq", "bc 4: 5:"}, 3},
				{"an order for each level", func(sess liteorm.Session, fs []olFlag) error {
					return orm.NewPreloader[olFlag](sess).
						With("Tags", orm.LoadOrderBy(query.Asc(query.Col[string]("value")))).
						With("Segments", byRank, byID).
						With("Segments.Parts", byRank, byID).
						Load(ctx, fs)
				}, [2]string{"abc 1:st 2:prq", "bc 4: 5:"}, 3},
				{"deleted rows of one path", func(sess liteorm.Session, fs []olFlag) error {
					return orm.NewPreloader[olFlag](sess).
						With("Segments", byRank).
						With("Tags", orm.LoadOrderBy(query.Asc(query.Col[string]("value")))).
						With("Segments.Parts", byRank, orm.LoadIncludeDeleted()).
						Load(ctx, fs)
				}, [2]string{"abc 0:z 1:st 2:prq", "bc 4: 5:"}, 3},
				{"a path through a many-to-many relation", func(sess liteorm.Session, fs []olFlag) error {
					if err := orm.NewPreloader[olFlag](sess).With("Tags", orm.LoadOrderBy(query.Desc(query.Col[string]("value")))).With("Tags.Flags", orm.LoadOrderBy(query.Desc(query.Col[int64]("id")))).Load(ctx, fs); err != nil {
						return err
					}
					if fl := fs[0].Tags[0].Flags; len(fl) != 2 || fl[0].ID != second.ID || fl[1].ID != first.ID {
						t.Errorf("the flags of tag c: %v, want the second and the first", fl)
					}
					return nil
				}, [2]string{"cba", "cb"}, 2},
			} {
				fs := []olFlag{{ID: first.ID}, {ID: second.ID}}
				cs := &countingSession{Session: b.db}
				if err := c.load(cs, fs); err != nil {
					t.Errorf("%s: %v", c.name, err)
					continue
				}
				if got := [2]string{fs[0].String(), fs[1].String()}; got != c.want {
					t.Errorf("%s: %q, want %q", c.name, got, c.want)
				}
				if cs.queries != c.queries {
					t.Errorf("%s: %d queries, want %d", c.name, cs.queries, c.queries)
				}
			}

			err := orm.NewPreloader[olFlag](b.db).With("Segments", byRank).With("Segments.Nope").Load(ctx, []olFlag{first})
			if err == nil || !strings.Contains(err.Error(), `"Segments.Nope"`) {
				t.Errorf("an unknown segment: %v, want an error naming the path", err)
			}

			// More owners than one statement can bind keep each owner's order.
			many := make([]olFlag, sqlgen.MaxBindArgs+10)
			for i := range many {
				many[i].ID = 1_000_000 + int64(i)
			}
			many[0].ID, many[len(many)-1].ID = first.ID, second.ID
			if err := orm.LoadPath(ctx, b.db, many, "Tags", orm.LoadWhere("rnk < ?", 9), orm.LoadOrderBy(query.Desc(query.Col[string]("value")))); err != nil {
				t.Fatal(err)
			}
			if a, z := many[0].String(), many[len(many)-1].String(); a != "cba" || z != "cb" {
				t.Errorf("over several statements: %q and %q, want cba and cb", a, z)
			}
		})
	}
}
