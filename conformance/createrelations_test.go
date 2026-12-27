package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type cwrFlag struct {
	ID        uint       `gorm:"primarykey"`
	Key       string     `gorm:"size:40;uniqueIndex:ux_cwr_flags_key"`
	OwnerID   *uint      `gorm:"column:owner_id"`
	Owner     *cwrUser   `gorm:"foreignKey:OwnerID"`
	Segments  []cwrSeg   `gorm:"foreignKey:FlagID"`
	Variants  []*cwrVar  `gorm:"foreignKey:FlagID"`
	Note      *cwrNote   `gorm:"foreignKey:FlagID"`
	Tags      []*cwrTag  `gorm:"many2many:cwr_flag_tags;joinForeignKey:flag_id;joinReferences:tag_id"`
	Marks     []cwrMark  `gorm:"polymorphic:Owner"`
	CreatedAt time.Time  `gorm:"autoCreateTime"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

type cwrSeg struct {
	ID     uint       `gorm:"primarykey"`
	FlagID uint       `gorm:"column:flag_id"`
	Name   string     `gorm:"size:40"`
	Flag   *cwrFlag   `gorm:"foreignKey:FlagID"`
	Dists  []cwrDist  `gorm:"foreignKey:SegID"`
	Marks  []*cwrMark `gorm:"polymorphic:Owner"`
}

type cwrVar struct {
	ID     uint   `gorm:"primarykey"`
	FlagID uint   `gorm:"column:flag_id"`
	Name   string `gorm:"size:40"`
}

type cwrDist struct {
	ID    uint `gorm:"primarykey"`
	SegID uint `gorm:"column:seg_id"`
	VarID uint `gorm:"column:var_id"`
}

type cwrNote struct {
	ID        uint      `gorm:"primarykey"`
	FlagID    uint      `gorm:"column:flag_id"`
	Text      string    `gorm:"size:40"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

// cwrWord has a key that the caller sets.
type cwrWord struct {
	Text string `orm:"text,pk,type:varchar(20)"`
}

func (cwrWord) TableName() string { return "cwr_words" }

type cwrTopic struct {
	ID    int64
	Words []cwrWord `orm:"m2m:cwr_topic_words,joinfk:topic_id,joinref:word"`
}

func (cwrTopic) TableName() string { return "cwr_topics" }

type cwrTag struct {
	ID        uint       `gorm:"primarykey"`
	Value     string     `gorm:"size:40;uniqueIndex:ux_cwr_tags_value"`
	Flags     []*cwrFlag `gorm:"many2many:cwr_flag_tags;joinForeignKey:tag_id;joinReferences:flag_id"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

type cwrMark struct {
	ID        uint   `gorm:"primarykey"`
	OwnerID   uint   `gorm:"column:owner_id"`
	OwnerType string `gorm:"column:owner_type;size:40"`
}

type cwrUser struct {
	ID   uint   `gorm:"primarykey"`
	Name string `gorm:"size:40"`
}

func (cwrFlag) TableName() string { return "cwr_flags" }
func (cwrSeg) TableName() string  { return "cwr_segs" }
func (cwrVar) TableName() string  { return "cwr_vars" }
func (cwrDist) TableName() string { return "cwr_dists" }
func (cwrNote) TableName() string { return "cwr_notes" }
func (cwrTag) TableName() string  { return "cwr_tags" }
func (cwrMark) TableName() string { return "cwr_marks" }
func (cwrUser) TableName() string { return "cwr_users" }

var cwrTables = []string{"cwr_flag_tags", "cwr_dists", "cwr_segs", "cwr_vars", "cwr_notes", "cwr_marks", "cwr_tags", "cwr_users", "cwr_flags"}

type cwrLink struct {
	FlagID uint `orm:"flag_id"`
	TagID  uint `orm:"tag_id"`
}

func (cwrLink) TableName() string { return "cwr_flag_tags" }

// cwrFixture is a flag with all its relations and the keys of its rows but the tags' set.
func cwrFixture() *cwrFlag {
	return &cwrFlag{
		ID: 100, Key: "fixture",
		Segments: []cwrSeg{{ID: 200, Name: "s", Dists: []cwrDist{{ID: 400, VarID: 300}, {ID: 401, VarID: 301}}}},
		Variants: []*cwrVar{{ID: 300, Name: "control"}, {ID: 301, Name: "treatment"}},
		Tags:     []*cwrTag{{Value: "tag1"}, {Value: "tag2"}},
	}
}

// cwrCase runs f on every backend with cwrTables created anew.
func cwrCase(t *testing.T, name string, f func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag])) {
	t.Run(name, func(t *testing.T) {
		for _, b := range liveBackends(t) {
			t.Run(string(b.id), func(t *testing.T) {
				dropTables(t, b.db, cwrTables...)
				t.Cleanup(func() { dropTables(t, b.db, cwrTables...) })
				if err := orm.AutoMigrateAll(context.Background(), b.db, []any{cwrFlag{}, cwrSeg{}, cwrVar{}, cwrDist{}, cwrNote{}, cwrTag{}, cwrMark{}, cwrUser{}}); err != nil {
					t.Fatal(err)
				}
				f(t, b.db, orm.NewRepo[cwrFlag](b.db))
			})
		}
	})
}

// cwrRows returns the rows of T in key order, whatever their soft-delete state.
func cwrRows[T any](t *testing.T, sess liteorm.Session) []T {
	t.Helper()
	rows, err := orm.NewRepo[T](sess).IncludeDeleted().OrderBy(query.Asc(query.Col[uint]("id"))).Find(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func cwrLinks(t *testing.T, sess liteorm.Session) []cwrLink {
	t.Helper()
	rows, err := query.Select[cwrLink](sess).OrderBy(query.Asc(query.Col[uint]("flag_id")), query.Asc(query.Col[uint]("tag_id"))).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// cwrCount returns the number of rows in all tables.
func cwrCount(t *testing.T, sess liteorm.Session) (n int) {
	t.Helper()
	for _, table := range cwrTables {
		c, err := query.Raw[int](context.Background(), sess, "SELECT count(*) FROM "+table)
		if err != nil {
			t.Fatal(err)
		}
		n += c[0]
	}
	return n
}

func cwrWantErr(t *testing.T, err error, target error, parts ...string) {
	t.Helper()
	if err == nil || target != nil && !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v, want %q in it", err, part)
		}
	}
}

// TestCreateWithRelations: which rows are written, with which keys.
func TestCreateWithRelations(t *testing.T) {
	ctx := context.Background()

	cwrCase(t, "set keys", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		f := cwrFixture()
		if err := flags.CreateWithRelations(ctx, f); err != nil {
			t.Fatal(err)
		}
		if got := cwrRows[cwrSeg](t, db); len(got) != 1 || got[0].ID != 200 || got[0].FlagID != 100 {
			t.Errorf("segments %+v", got)
		}
		if got := cwrRows[cwrVar](t, db); !slices.Equal(got, []cwrVar{{300, 100, "control"}, {301, 100, "treatment"}}) {
			t.Errorf("variants %+v", got)
		}
		if got := cwrRows[cwrDist](t, db); !slices.Equal(got, []cwrDist{{400, 200, 300}, {401, 200, 301}}) {
			t.Errorf("distributions %+v", got)
		}
		if f.Tags[0].ID == 0 || f.Tags[1].ID == 0 || f.CreatedAt.IsZero() {
			t.Errorf("tags %+v %+v, created at %v", f.Tags[0], f.Tags[1], f.CreatedAt)
		}
		if got := cwrLinks(t, db); !slices.Equal(got, []cwrLink{{100, f.Tags[0].ID}, {100, f.Tags[1].ID}}) {
			t.Errorf("links %+v", got)
		}
	})

	cwrCase(t, "generated keys", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		if err := flags.Create(ctx, &cwrFlag{Key: "first"}); err != nil { // so that keys differ from positions
			t.Fatal(err)
		}
		f := &cwrFlag{
			Key: "all",
			// The leftover foreign key and type are overwritten, and Flag points back at the owner.
			Segments: []cwrSeg{
				{Name: "a", FlagID: 77, Marks: []*cwrMark{{OwnerID: 9, OwnerType: "other"}}},
				{Name: "b", Dists: []cwrDist{{VarID: 1}, {VarID: 2}}},
			},
			Variants: []*cwrVar{{Name: "v"}},
			Note:     &cwrNote{Text: "n"},
			Marks:    []cwrMark{{}},
		}
		f.Segments[1].Flag = f
		if err := flags.CreateWithRelations(ctx, f); err != nil {
			t.Fatal(err)
		}
		segs := cwrRows[cwrSeg](t, db)
		if len(segs) != 2 || segs[0].FlagID != f.ID || segs[1].FlagID != f.ID || segs[0].ID != f.Segments[0].ID || segs[1].ID != f.Segments[1].ID || segs[0].Name != "a" {
			t.Fatalf("segments %+v of flag %d, structs %+v", segs, f.ID, f.Segments)
		}
		if got := cwrRows[cwrDist](t, db); !slices.Equal(got, f.Segments[1].Dists) || got[0].SegID != segs[1].ID {
			t.Errorf("distributions %+v, structs %+v", got, f.Segments[1].Dists)
		}
		if got := cwrRows[cwrNote](t, db); len(got) != 1 || got[0].FlagID != f.ID || got[0].CreatedAt.IsZero() || got[0].ID != f.Note.ID {
			t.Errorf("notes %+v, struct %+v", got, f.Note)
		}
		want := []cwrMark{{f.Marks[0].ID, f.ID, "cwr_flags"}, {f.Segments[0].Marks[0].ID, segs[0].ID, "cwr_segs"}}
		if got := cwrRows[cwrMark](t, db); !slices.Equal(got, want) || f.Marks[0] != want[0] || *f.Segments[0].Marks[0] != want[1] {
			t.Errorf("marks %+v, want %+v; structs %+v, %+v", got, want, f.Marks[0], *f.Segments[0].Marks[0])
		}
	})

	cwrCase(t, "without relations", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		f := &cwrFlag{Key: "alone"}
		if err := flags.CreateWithRelations(ctx, f); err != nil || f.ID == 0 {
			t.Fatalf("key %d, %v", f.ID, err)
		}
		if n := cwrCount(t, db); n != 1 {
			t.Errorf("%d rows, want 1", n)
		}
	})

	cwrCase(t, "links", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		tags := orm.NewRepo[cwrTag](db)
		old, gone := &cwrTag{Value: "old"}, &cwrTag{Value: "gone"}
		for _, tag := range []*cwrTag{old, gone} {
			if err := tags.Create(ctx, tag); err != nil {
				t.Fatal(err)
			}
		}
		if err := tags.Delete(ctx, gone); err != nil {
			t.Fatal(err)
		}
		before := cwrRows[cwrTag](t, db)
		// A tag with a key is linked and no more: the other fields are stale or refused in
		// a row of its own. The same one twice is one link, and a deleted row exists.
		stale := &cwrTag{ID: old.ID, Value: "stale", Flags: []*cwrFlag{nil}}
		f := &cwrFlag{Key: "linked", Tags: []*cwrTag{stale, {Value: "new"}, {ID: old.ID}, {ID: gone.ID}}}
		if err := flags.CreateWithRelations(ctx, f); err != nil {
			t.Fatal(err)
		}
		after := cwrRows[cwrTag](t, db)
		if len(after) != 3 || !reflect.DeepEqual(after[:2], before) || after[2].Value != "new" || after[2].ID != f.Tags[1].ID {
			t.Errorf("tags %+v, before %+v", after, before)
		}
		if got := cwrLinks(t, db); !slices.Equal(got, []cwrLink{{f.ID, old.ID}, {f.ID, gone.ID}, {f.ID, f.Tags[1].ID}}) {
			t.Errorf("links %+v", got)
		}
	})

	cwrCase(t, "shared pointers and cycles", func(t *testing.T, db *liteorm.DB, _ *orm.Repo[cwrFlag]) {
		shared := &cwrTag{Value: "shared"}
		one := &cwrFlag{Key: "one", Tags: []*cwrTag{shared}}
		two := &cwrFlag{Key: "two", Tags: []*cwrTag{shared}}
		shared.Flags = []*cwrFlag{one, two}
		if err := orm.NewRepo[cwrTag](db).CreateWithRelations(ctx, shared); err != nil {
			t.Fatal(err)
		}
		if tags, flags := cwrRows[cwrTag](t, db), cwrRows[cwrFlag](t, db); len(tags) != 1 || len(flags) != 2 {
			t.Errorf("tags %+v, flags %+v", tags, flags)
		}
		if got := cwrLinks(t, db); !slices.Equal(got, []cwrLink{{one.ID, shared.ID}, {two.ID, shared.ID}}) {
			t.Errorf("links %+v", got)
		}
	})

	cwrCase(t, "omit", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		deleted := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
		f := cwrFixture()
		owner := uint(7)
		f.DeletedAt, f.OwnerID = &deleted, &owner
		if err := flags.Omit("Segments", "Tags", "owner_id").CreateWithRelations(ctx, f); err != nil {
			t.Fatal(err)
		}
		if len(cwrRows[cwrSeg](t, db)) != 0 || len(cwrRows[cwrTag](t, db)) != 0 || len(cwrRows[cwrVar](t, db)) != 2 {
			t.Error("Omit wrote the fields it names, or left out others")
		}
		if got := cwrRows[cwrFlag](t, db); len(got) != 1 || got[0].DeletedAt == nil || !got[0].DeletedAt.Equal(deleted) || got[0].OwnerID != nil {
			t.Errorf("flags %+v, want one deleted at %v without an owner", got, deleted)
		}
	})
}

// TestCreateWithRelationsFailures: a failure names the row, leaves nothing written and
// puts the keys back.
func TestCreateWithRelationsFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(f *cwrFlag)
		is     error
		path   string
	}{
		{"owner's key is taken", func(f *cwrFlag) { f.ID = 100; f.Key = "other" }, liteorm.ErrUnique, "cwrFlag: "},
		{"child's key is taken", func(f *cwrFlag) { f.Variants[1].ID = 301 }, liteorm.ErrUnique, "cwrFlag.Variants[1]: "},
		{"grandchild's key is taken", func(f *cwrFlag) { f.Segments[1].Dists[0].ID = 401 }, liteorm.ErrUnique, "cwrFlag.Segments[1].Dists[0]: "},
		{"unique value is taken", func(f *cwrFlag) { f.Tags[1].Value = "tag2" }, liteorm.ErrUnique, "cwrFlag.Tags[1]: "},
		{"two new tags with one value", func(f *cwrFlag) { f.Tags[1].Value = f.Tags[0].Value }, liteorm.ErrUnique, "cwrFlag.Tags[1]: "},
		{"linked tag doesn't exist", func(f *cwrFlag) { f.Tags = append(f.Tags, &cwrTag{ID: 9999, Value: "x"}) }, liteorm.ErrNoRows, "cwrFlag.Tags[2]: no cwrTag has the key 9999"},
	} {
		cwrCase(t, tc.name, func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
			if err := flags.CreateWithRelations(ctx, cwrFixture()); err != nil {
				t.Fatal(err)
			}
			links, count := cwrLinks(t, db), cwrCount(t, db)
			build := func() *cwrFlag {
				f := &cwrFlag{
					Key:      "new",
					Segments: []cwrSeg{{Name: "a"}, {Name: "b", FlagID: 5, Dists: []cwrDist{{VarID: 1}}}},
					Variants: []*cwrVar{{Name: "v"}, {Name: "w"}},
					Tags:     []*cwrTag{{Value: "x"}, {Value: "y"}},
				}
				tc.change(f)
				return f
			}
			f, want := build(), build()
			cwrWantErr(t, flags.CreateWithRelations(ctx, f), tc.is, "orm: CreateWithRelations: "+tc.path)
			if n := cwrCount(t, db); n != count || !slices.Equal(cwrLinks(t, db), links) {
				t.Errorf("%d rows after the failure, %d before; links %+v", n, count, cwrLinks(t, db))
			}
			f.CreatedAt = time.Time{}
			if !reflect.DeepEqual(f, want) {
				t.Errorf("the structs after the failure: %+v, want %+v", f, want)
			}
		})
	}

	cwrCase(t, "a missing row under a key of the caller's", func(t *testing.T, db *liteorm.DB, _ *orm.Repo[cwrFlag]) {
		dropTables(t, db, "cwr_topic_words", "cwr_topics", "cwr_words")
		t.Cleanup(func() { dropTables(t, db, "cwr_topic_words", "cwr_topics", "cwr_words") })
		if err := orm.AutoMigrateAll(ctx, db, []any{cwrWord{}, cwrTopic{}}); err != nil {
			t.Fatal(err)
		}
		err := orm.NewRepo[cwrTopic](db).CreateWithRelations(ctx, &cwrTopic{Words: []cwrWord{{Text: "go"}}})
		cwrWantErr(t, err, liteorm.ErrNoRows, "orm: CreateWithRelations: cwrTopic.Words[0]: no cwrWord has the key go; create it first: ")
	})

	cwrCase(t, "a link that can't be written", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		dropTables(t, db, "cwr_flag_tags")
		cwrWantErr(t, flags.CreateWithRelations(ctx, cwrFixture()), nil, "orm: CreateWithRelations: cwrFlag.Tags[0]: ")
		if n := len(cwrRows[cwrFlag](t, db)); n != 0 {
			t.Errorf("%d flags, want none", n)
		}
	})
}

// TestCreateWithRelationsInCallersTransaction: the caller decides what a failure
// undoes, and structs that keep their keys after a rollback are not to be used again.
func TestCreateWithRelationsInCallersTransaction(t *testing.T) {
	ctx := context.Background()
	cwrCase(t, "commit", func(t *testing.T, db *liteorm.DB, _ *orm.Repo[cwrFlag]) {
		err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
			return orm.NewRepo[cwrFlag](tx).CreateWithRelations(ctx, cwrFixture())
		})
		if n := cwrCount(t, db); err != nil || n != 10 {
			t.Errorf("%d rows, %v; want 10", n, err)
		}
	})
	cwrCase(t, "rollback", func(t *testing.T, db *liteorm.DB, flags *orm.Repo[cwrFlag]) {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f := cwrFixture()
		if err := orm.NewRepo[cwrFlag](tx).CreateWithRelations(ctx, f); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if n := cwrCount(t, db); n != 0 || f.Tags[0].ID == 0 {
			t.Fatalf("%d rows after the rollback, tag key %d", n, f.Tags[0].ID)
		}
		cwrWantErr(t, flags.CreateWithRelations(ctx, f), liteorm.ErrNoRows, "cwrFlag.Tags[0]")
	})
}

type cwhOwner struct {
	ID    string    `orm:"id,pk,size:20"`
	Name  string    `orm:"name,size:20"`
	Kids  []cwhKid  `orm:"fk:owner_id"`
	Peers []cwhPeer `orm:"m2m:cwh_owner_peers"`
}

type cwhKid struct {
	ID      int64
	OwnerID string `orm:"owner_id,size:20"`
	Name    string `orm:"name,size:20"`
}

type cwhPeer struct {
	ID   string `orm:"id,pk,size:20"`
	Name string `orm:"name,size:20"`
}

func (cwhOwner) TableName() string { return "cwh_owners" }
func (cwhKid) TableName() string   { return "cwh_kids" }
func (cwhPeer) TableName() string  { return "cwh_peers" }

// cwhLog is what the hooks of the cwh models saw.
var cwhLog []string

func cwhKids(ctx context.Context, sess liteorm.Session) int64 {
	n, err := query.Select[cwhKid](sess).Count(ctx)
	if err != nil {
		panic(err)
	}
	return n
}

func (o *cwhOwner) BeforeSave(_ context.Context, ev *orm.Event[cwhOwner]) error {
	cwhLog = append(cwhLog, fmt.Sprint("owner before save ", ev.Columns))
	return nil
}

func (o *cwhOwner) BeforeCreate(context.Context, *orm.Event[cwhOwner]) error {
	o.ID = "o-" + o.Name
	if o.Name == "fills" {
		o.Kids = []cwhKid{{Name: "hooked"}}
	}
	return nil
}

func (o *cwhOwner) AfterCreate(ctx context.Context, ev *orm.Event[cwhOwner]) error {
	cwhLog = append(cwhLog, fmt.Sprintf("owner after create, %d kids", cwhKids(ctx, ev.Sess)))
	return nil
}

func (k *cwhKid) BeforeCreate(_ context.Context, ev *orm.Event[cwhKid]) error {
	cwhLog = append(cwhLog, fmt.Sprintf("kid %s of %s %v", k.Name, k.OwnerID, ev.Columns))
	return nil
}

func (k *cwhKid) AfterSave(ctx context.Context, ev *orm.Event[cwhKid]) error {
	cwhLog = append(cwhLog, fmt.Sprintf("kid %s saved, has a key: %v, %d kids", k.Name, k.ID != 0, cwhKids(ctx, ev.Sess)))
	if k.Name == "refused" {
		return errors.New("refused by its hook")
	}
	return nil
}

func (p *cwhPeer) BeforeCreate(context.Context, *orm.Event[cwhPeer]) error {
	cwhLog = append(cwhLog, "peer "+p.Name)
	p.ID = "p-" + p.Name
	return nil
}

// TestCreateWithRelationsHooks: each inserted row fires its create hooks, with the key
// of its owner set and before its own children exist; a linked row fires none.
func TestCreateWithRelationsHooks(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"cwh_owner_peers", "cwh_kids", "cwh_peers", "cwh_owners"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{cwhOwner{}, cwhKid{}, cwhPeer{}}); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[cwhOwner](b.db)
			if err := orm.NewRepo[cwhPeer](b.db).Create(ctx, &cwhPeer{Name: "old"}); err != nil {
				t.Fatal(err)
			}

			cwhLog = nil
			o := &cwhOwner{Name: "a", Kids: []cwhKid{{Name: "k1"}, {Name: "k2"}}, Peers: []cwhPeer{{ID: "p-old", Name: "ignored"}, {Name: "new"}}}
			if err := repo.CreateWithRelations(ctx, o); err != nil {
				t.Fatal(err)
			}
			want := []string{
				"owner before save [id name]", "owner after create, 0 kids",
				"kid k1 of o-a [owner_id name]", "kid k1 saved, has a key: true, 1 kids",
				"kid k2 of o-a [owner_id name]", "kid k2 saved, has a key: true, 2 kids",
				"peer new",
			}
			if !slices.Equal(cwhLog, want) {
				t.Errorf("hooks saw\n%s\nwant\n%s", strings.Join(cwhLog, "\n"), strings.Join(want, "\n"))
			}
			if n, err := orm.AssociationOf[cwhOwner, cwhPeer](b.db, o, "Peers"); err != nil {
				t.Fatal(err)
			} else if c, err := n.Count(ctx); err != nil || c != 2 {
				t.Errorf("%d peers linked, %v; want 2", c, err)
			}

			filled := &cwhOwner{Name: "fills"}
			if err := repo.CreateWithRelations(ctx, filled); err != nil || len(filled.Kids) != 1 || filled.Kids[0].ID == 0 {
				t.Errorf("a field filled by a hook: %+v, %v", filled.Kids, err)
			}

			before := cwhKids(ctx, b.db)
			refused := &cwhOwner{Name: "r", Kids: []cwhKid{{Name: "ok"}, {Name: "refused"}}, Peers: []cwhPeer{{Name: "z"}}}
			cwrWantErr(t, repo.CreateWithRelations(ctx, refused), nil, "cwhOwner.Kids[1]: refused by its hook")
			if n := cwhKids(ctx, b.db); n != before || refused.ID != "" || refused.Kids[0].ID != 0 || refused.Kids[0].OwnerID != "" {
				t.Errorf("after the failure: %d kids, want %d; structs %+v", n, before, refused)
			}
		})
	}
}
