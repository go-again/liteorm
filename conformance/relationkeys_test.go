package conformance_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rkUser struct {
	ID      int64
	Code    string    `orm:"code,size:20,uniqueindex:ux_rk_users_code,notnull"`
	Friends []rkUser  `orm:"m2m:rk_friends"`
	Badges  []rkBadge `orm:"m2m:rk_user_badges,references:Code,joinref:badge_code"`
}

type rkBadge struct {
	ID   int64
	Code string `orm:"code,size:20,uniqueindex:ux_rk_badges_code,notnull"`
}

// rkTicket has a key named after the type of its relations beside the one named after
// each field.
type rkTicket struct {
	ID         int64
	RkUserID   int64
	ApproverID int64
	RkUser     *rkUser
	Approver   *rkUser
}

type rkCountry struct {
	Code string `gorm:"primaryKey;size:2"`
	Name string `gorm:"size:40"`
}

// rkBoss and rkDesk each hold a key named after the other, so that a relation between
// them is a has-one to gorm and a belongs-to without the tag.
type rkBoss struct {
	ID            int64      `gorm:"primaryKey"`
	RkDeskID      int64      `gorm:"not null"`
	RkDesk        *rkDesk    `gorm:"constraint:OnDelete:CASCADE"`
	RkCountryCode string     `gorm:"size:2"`
	RkCountry     *rkCountry `gorm:"constraint:OnDelete:CASCADE"`
}

type rkDesk struct {
	ID       int64 `gorm:"primaryKey"`
	RkBossID int64 `gorm:"not null"`
}

func (rkUser) TableName() string    { return "rk_users" }
func (rkBadge) TableName() string   { return "rk_badges" }
func (rkTicket) TableName() string  { return "rk_tickets" }
func (rkCountry) TableName() string { return "rk_countries" }
func (rkBoss) TableName() string    { return "rk_bosses" }
func (rkDesk) TableName() string    { return "rk_desks" }

// TestRelationKeys: loads, writes and the foreign keys of a new table join on the key
// named after the relation field.
func TestRelationKeys(t *testing.T) {
	ctx := context.Background()
	tables := []string{"rk_tickets", "rk_friends", "rk_user_badges", "rk_users", "rk_badges", "rk_desks", "rk_bosses", "rk_countries"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{rkBadge{}, rkUser{}, rkTicket{}, rkCountry{}, rkBoss{}, rkDesk{}}); err != nil {
				t.Fatal(err)
			}
			users := []*rkUser{{Code: "ann"}, {Code: "bob"}, {Code: "cid"}}
			for _, u := range users {
				if err := orm.NewRepo[rkUser](b.db).Create(ctx, u); err != nil {
					t.Fatal(err)
				}
			}
			ann, bob, cid := users[0], users[1], users[2]
			t.Run("two belongs-to of one type", func(t *testing.T) { rkTwoBelongsTo(t, b.db, ann, bob) })
			t.Run("many-to-many with itself", func(t *testing.T) { rkSelfLinks(t, b.db, ann, bob, cid) })
			t.Run("many-to-many by another column", func(t *testing.T) { rkLinksByCode(t, b.db, ann) })
			t.Run("gorm tags", func(t *testing.T) { rkGormTags(t, b.db) })
		})
	}
}

func rkTwoBelongsTo(t *testing.T, db *liteorm.DB, ann, bob *rkUser) {
	ctx := context.Background()
	if err := orm.NewRepo[rkTicket](db).Create(ctx, &rkTicket{RkUserID: ann.ID, ApproverID: bob.ID}); err != nil {
		t.Fatal(err)
	}
	tickets, err := orm.NewRepo[rkTicket](db).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.NewPreloader[rkTicket](db).With("RkUser").With("Approver").Load(ctx, tickets); err != nil {
		t.Fatal(err)
	}
	if got := tickets[0]; got.RkUser == nil || got.Approver == nil || got.RkUser.Code != "ann" || got.Approver.Code != "bob" {
		t.Errorf("user %+v, approver %+v; want ann and bob", got.RkUser, got.Approver)
	}
	// Each relation's constraint is on its own column.
	dropTables(t, db, "rk_tickets")
	if err := orm.AutoMigrate[rkTicket](ctx, db, orm.WithForeignKeys()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []rkTicket{{RkUserID: ann.ID, ApproverID: 999}, {RkUserID: 999, ApproverID: bob.ID}} {
		if err := orm.NewRepo[rkTicket](db).Create(ctx, &bad); err == nil {
			t.Errorf("%+v was stored, want a foreign key violation", bad)
		}
	}
	if err := orm.NewRepo[rkTicket](db).Create(ctx, &rkTicket{RkUserID: ann.ID, ApproverID: bob.ID}); err != nil {
		t.Error(err)
	}
	dropTables(t, db, "rk_tickets")
}

func rkCodes(users []rkUser) []string {
	var codes []string
	for _, u := range users {
		codes = append(codes, u.Code)
	}
	slices.Sort(codes)
	return codes
}

func rkSelfLinks(t *testing.T, db *liteorm.DB, ann, bob, cid *rkUser) {
	ctx := context.Background()
	friends := func(u *rkUser) []string {
		t.Helper()
		us := []rkUser{*u}
		if err := orm.Load[rkUser, rkUser](ctx, db, us, "Friends"); err != nil {
			t.Fatal(err)
		}
		return rkCodes(us[0].Friends)
	}
	if err := orm.Attach(ctx, db, ann, "Friends", bob, cid); err != nil {
		t.Fatal(err)
	}
	if got := friends(ann); !slices.Equal(got, []string{"bob", "cid"}) {
		t.Errorf("friends of ann: %v, want bob and cid", got)
	}
	if got := friends(bob); len(got) != 0 {
		t.Errorf("friends of bob: %v, want none", got)
	}
	rel, err := orm.AssociationOf[rkUser, rkUser](db, bob, "Friends")
	if err != nil {
		t.Fatal(err)
	}
	if err := rel.Attach(ctx, ann); err != nil {
		t.Fatal(err)
	}
	if err := rel.Replace(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if n, err := rel.Count(ctx); err != nil || n != 1 {
		t.Errorf("bob has %d friends, %v; want 1", n, err)
	}
	if got := friends(bob); !slices.Equal(got, []string{"cid"}) {
		t.Errorf("friends of bob: %v, want cid", got)
	}
	if err := orm.Detach(ctx, db, ann, "Friends", cid); err != nil {
		t.Fatal(err)
	}
	if got := friends(ann); !slices.Equal(got, []string{"bob"}) {
		t.Errorf("friends of ann: %v, want bob", got)
	}
	dan := &rkUser{Code: "dan", Friends: []rkUser{{Code: "eve"}, *ann}}
	if err := orm.NewRepo[rkUser](db).CreateWithRelations(ctx, dan); err != nil {
		t.Fatal(err)
	}
	if got := friends(dan); !slices.Equal(got, []string{"ann", "eve"}) {
		t.Errorf("friends of dan: %v, want ann and eve", got)
	}
	type link struct{ RkUserID, FriendID int64 }
	links, err := query.Raw[link](ctx, db, "SELECT rk_user_id, friend_id FROM rk_friends WHERE friend_id = "+strconv.FormatInt(ann.ID, 10))
	if err != nil || !slices.Equal(links, []link{{dan.ID, ann.ID}}) {
		t.Errorf("links to ann: %v, %v; want one from dan", links, err)
	}
}

func rkLinksByCode(t *testing.T, db *liteorm.DB, ann *rkUser) {
	ctx := context.Background()
	old := &rkBadge{Code: "old"}
	if err := orm.NewRepo[rkBadge](db).Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach(ctx, db, ann, "Badges", old); err != nil {
		t.Fatal(err)
	}
	fay := &rkUser{Code: "fay", Badges: []rkBadge{{Code: "new"}, *old}}
	if err := orm.NewRepo[rkUser](db).CreateWithRelations(ctx, fay); err != nil {
		t.Fatal(err)
	}
	us := []rkUser{*ann, {ID: fay.ID}}
	if err := orm.Load[rkUser, rkBadge](ctx, db, us, "Badges"); err != nil {
		t.Fatal(err)
	}
	if a, f := us[0].Badges, us[1].Badges; len(a) != 1 || a[0].Code != "old" || len(f) != 2 {
		t.Errorf("badges of ann %+v, of fay %+v", a, f)
	}
	codes, err := query.Raw[string](ctx, db, "SELECT badge_code FROM rk_user_badges ORDER BY badge_code")
	if err != nil || !slices.Equal(codes, []string{"new", "old", "old"}) {
		t.Errorf("the join table holds %v, %v; want the codes", codes, err)
	}
}

func rkGormTags(t *testing.T, db *liteorm.DB) {
	ctx := context.Background()
	if err := orm.NewRepo[rkCountry](db).Create(ctx, &rkCountry{Code: "de", Name: "Germany"}); err != nil {
		t.Fatal(err)
	}
	boss, other := &rkBoss{RkDeskID: 1, RkCountryCode: "de"}, &rkBoss{RkDeskID: 2, RkCountryCode: "de"}
	for _, b := range []*rkBoss{boss, other} {
		if err := orm.NewRepo[rkBoss](db).Create(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	desks := []*rkDesk{{RkBossID: other.ID}, {RkBossID: boss.ID}}
	if err := orm.NewRepo[rkDesk](db).CreateMany(ctx, desks, 0); err != nil {
		t.Fatal(err)
	}
	got, err := orm.NewRepo[rkBoss](db).Filter(query.Col[int64]("id").Eq(boss.ID)).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := orm.NewPreloader[rkBoss](db).With("RkDesk").With("RkCountry").Load(ctx, got); err != nil {
		t.Fatal(err)
	}
	if d := got[0].RkDesk; d == nil || d.RkBossID != boss.ID {
		t.Errorf("desk %+v, want the one that names the boss %d", d, boss.ID)
	}
	if c := got[0].RkCountry; c == nil || c.Name != "Germany" {
		t.Errorf("country %+v, want Germany", c)
	}
}
