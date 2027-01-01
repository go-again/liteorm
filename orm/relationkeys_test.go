package orm_test

import (
	"cmp"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/orm"
)

// relationKeys describes how the relation field of model joins: its kind and the foreign
// key with the column it refers to, or for a many-to-many the join table's columns.
func relationKeys(model reflect.Type, field string) string {
	s, err := orm.SchemaOfType(model)
	if err != nil {
		return err.Error()
	}
	r := s.Relations[field]
	switch {
	case r == nil:
		return "no relation " + field
	case r.Kind == orm.RelManyToMany:
		return fmt.Sprintf("%v %s(%s->%s, %s->%s)", r.Kind, r.JoinTable, r.OwnerFK, r.OwnerKey, r.TargetFK, r.TargetKey)
	case r.Kind == orm.RelBelongsTo:
		return fmt.Sprintf("%v %s->%s", r.Kind, r.OwnerKey, r.TargetKey)
	}
	return fmt.Sprintf("%v %s->%s", r.Kind, r.TargetKey, r.OwnerKey)
}

// The models below are read as GORM reads them, and the wanted keys are the ones GORM's
// own schema parser gives.

type RkUser struct {
	ID       uint
	Code     string
	RkTeamID uint
}

type RkTicket struct {
	ID         uint
	RkUserID   uint
	ApproverID uint
	RkUser     *RkUser
	Approver   *RkUser
}

type RkCountry struct {
	Code string `gorm:"primaryKey"`
	Name string
}

type RkCity struct {
	ID            uint
	RkCountryCode string
	RkCountry     RkCountry
	HomeCode      string
	Home          *RkCountry
}

// RkBoss and RkDesk each hold a key named after the other.
type RkBoss struct {
	ID       uint
	RkDeskID uint
	RkDesk   *RkDesk
}

type RkDesk struct {
	ID       uint
	RkBossID uint
	RkBoss   *RkBoss
}

type RkBossFirst struct {
	ID       uint
	RkSeatID uint
	RkSeat   *RkSeat `gorm:"belongsTo:x"`
}

type RkSeat struct {
	ID            uint
	RkBossFirstID uint
}

type RkNode struct {
	ID       uint
	ParentID uint
	RkNodeID uint
	Parent   *RkNode
	RkNode   *RkNode
	Children []RkNode `gorm:"foreignKey:ParentID"`
}

type RkInvoice struct {
	ID         uint
	BuyerCode  string
	Buyer      *RkUser `gorm:"references:Code"`
	SellerName string
	Seller     *RkUser `gorm:"foreignKey:seller_name;references:Code"`
}

type RkStamp struct {
	EditorID uint
	Editor   *RkUser
}

type RkDoc struct {
	ID      uint
	Draft   RkStamp `gorm:"embedded;embeddedPrefix:draft_"`
	RkStamp `gorm:"embeddedPrefix:final_"`
}

type RkMember struct {
	ID       uint
	Friends  []*RkMember `gorm:"many2many:rk_friends"`
	Children []RkMember  `gorm:"many2many:RkFamily"`
	RkMember []RkMember  `gorm:"many2many:rk_same"`
	Rivals   []RkMember  `gorm:"many2many:rk_rivals;joinForeignKey:LeftID;joinReferences:RightID"`
	Fans     []RkMember  `gorm:"many2many:rk_fans;joinForeignKey:IdolID"`
	Visited  []RkCountry `gorm:"many2many:rk_visits"`
	Known    []RkUser    `gorm:"many2many:rk_known;references:Code"`
}

type RkPhoto struct {
	ID        uint
	Code      uint
	OwnerID   uint
	OwnerType string
	Notes     []RkPhoto `gorm:"polymorphic:Owner;foreignKey:Code"`
}

func TestRelationKeysAsGorm(t *testing.T) {
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	for _, tc := range []struct {
		model       any
		field, want string
	}{
		{RkTicket{}, "RkUser", "belongs-to rk_user_id->id"},
		{RkTicket{}, "Approver", "belongs-to approver_id->id"},
		{RkCity{}, "RkCountry", "belongs-to rk_country_code->code"},
		{RkCity{}, "Home", "belongs-to home_code->code"},
		{RkBoss{}, "RkDesk", "has-one rk_boss_id->id"},
		{RkDesk{}, "RkBoss", "has-one rk_desk_id->id"},
		{RkBossFirst{}, "RkSeat", "belongs-to rk_seat_id->id"},
		{RkNode{}, "Parent", "belongs-to parent_id->id"},
		{RkNode{}, "RkNode", "belongs-to rk_node_id->id"},
		{RkNode{}, "Children", "has-many parent_id->id"},
		{RkInvoice{}, "Buyer", "belongs-to buyer_code->code"},
		{RkInvoice{}, "Seller", "belongs-to seller_name->code"},
		{RkMember{}, "Friends", "many-to-many rk_friends(rk_member_id->id, friend_id->id)"},
		{RkMember{}, "Children", "many-to-many rk_families(rk_member_id->id, child_id->id)"},
		{RkMember{}, "RkMember", "many-to-many rk_same(rk_member_id->id, rk_member_id_reference->id)"},
		{RkMember{}, "Rivals", "many-to-many rk_rivals(left_id->id, right_id->id)"},
		{RkMember{}, "Fans", "many-to-many rk_fans(idol_id->id, rk_member_id->id)"},
		{RkMember{}, "Visited", "many-to-many rk_visits(rk_member_id->id, rk_country_code->code)"},
		{RkMember{}, "Known", "many-to-many rk_known(rk_member_id->id, rk_user_code->code)"},
		{RkPhoto{}, "Notes", "has-many owner_id->code"},
	} {
		if got := relationKeys(reflect.TypeOf(tc.model), tc.field); got != tc.want {
			t.Errorf("%T.%s: %s, want %s", tc.model, tc.field, got, tc.want)
		}
	}
	// One field in two structs embedded with a prefix: each has its own key.
	s, err := orm.SchemaOf[RkDoc]()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Relations["Editor"].OwnerKey; got != "final_editor_id" {
		t.Errorf("RkDoc.Editor joins on %q, want final_editor_id", got)
	}
}

// A gorm tag on the field is enough to have it read as GORM reads it, under any naming.
type rkTagged struct {
	ID       uint
	RkUserID uint
	OtherID  uint
	Other    *RkUser `gorm:"constraint:OnDelete:CASCADE"`
	RkMateID uint
	RkMate   *RkMate `gorm:"constraint:OnDelete:CASCADE"`
}

type RkMate struct {
	ID         uint
	RkTaggedID uint `gorm:"column:rk_tagged_id"`
}

func TestRelationKeysOfGormTaggedField(t *testing.T) {
	for field, want := range map[string]string{"Other": "belongs-to other_id->id", "RkMate": "has-one rk_tagged_id->id"} {
		if got := relationKeys(reflect.TypeFor[rkTagged](), field); got != want {
			t.Errorf("%s: %s, want %s", field, got, want)
		}
	}
}

type rkPerson struct {
	ID   int64
	Code string
}

type rkBothKeys struct {
	ID         int64
	RkPersonID int64
	ApproverID int64
	Approver   *rkPerson
	RkPerson   *rkPerson
}

type rkTypeKey struct {
	ID         int64
	RkPersonID int64
	Writer     *rkPerson
}

type rkNamedKey struct {
	ID         int64
	ApproverID int64 `orm:"signed_by"`
	Approver   *rkPerson
}

type rkExplicitKey struct {
	ID         int64
	RkPersonID int64
	ApproverID int64
	Approver   *rkPerson `orm:"fk:rk_person_id"`
	Coder      *rkPerson `orm:"fk:ApproverID,references:Code"`
}

type rkMutualA struct {
	ID          int64
	RkMutualB   *rkMutualB
	RkMutualBID int64 `orm:"rk_mutual_b_id"`
}

type rkMutualB struct {
	ID          int64
	RkMutualAID int64 `orm:"rk_mutual_a_id"`
}

type rkMeta struct {
	EditorID int64
	Editor   *rkPerson
}

type rkPrefixed struct {
	ID       int64
	rkMeta   `orm:"embedded,embeddedprefix:final_"`
	EditorID int64
}

type rkSelf struct {
	ID      int64
	Friends []rkSelf   `orm:"m2m:rk_pals"`
	Rivals  []rkSelf   `orm:"m2m:rk_foes,joinfk:rk_self_id,joinref:foe_id"`
	Codes   []rkPerson `orm:"m2m:rk_codes,references:Code"`
}

func TestRelationKeysNative(t *testing.T) {
	for _, tc := range []struct {
		model       any
		field, want string
	}{
		{rkBothKeys{}, "Approver", "belongs-to approver_id->id"},
		{rkBothKeys{}, "RkPerson", "belongs-to rk_person_id->id"},
		{rkTypeKey{}, "Writer", "belongs-to rk_person_id->id"},
		{rkNamedKey{}, "Approver", "belongs-to signed_by->id"},
		{rkExplicitKey{}, "Approver", "belongs-to rk_person_id->id"},
		{rkExplicitKey{}, "Coder", "belongs-to approver_id->code"},
		{rkMutualA{}, "RkMutualB", "belongs-to rk_mutual_b_id->id"},
		{rkPrefixed{}, "Editor", "belongs-to final_editor_id->id"},
		{rkSelf{}, "Friends", "many-to-many rk_pals(rk_self_id->id, friend_id->id)"},
		{rkSelf{}, "Rivals", "many-to-many rk_foes(rk_self_id->id, foe_id->id)"},
		{rkSelf{}, "Codes", "many-to-many rk_codes(rk_self_id->id, rk_person_id->code)"},
	} {
		if got := relationKeys(reflect.TypeOf(tc.model), tc.field); got != tc.want {
			t.Errorf("%T.%s: %s, want %s", tc.model, tc.field, got, tc.want)
		}
	}
}

type rkClaimed struct {
	ID         int64
	RkPersonID int64
	RkPerson   *rkPerson
	Approver   *rkPerson
}

type rkClaimedTwice struct {
	ID         int64
	RkPersonID int64
	Writer     *rkPerson
	Approver   *rkPerson
}

type rkClaimedByTag struct {
	ID         int64
	RkPersonID int64
	Writer     *rkPerson `orm:"fk:rk_person_id"`
	Approver   *rkPerson
}

type rkClaimedGorm struct {
	ID         int64
	RkPersonID int64
	RkPerson   *rkPerson
	Approver   *rkPerson `gorm:"constraint:OnDelete:CASCADE"`
}

type rkSameJoin struct {
	ID      int64
	Friends []rkSameJoin `orm:"m2m:rk_same,joinfk:pal_id,joinref:PAL_ID"`
}

type rkSameName struct {
	ID         int64
	RkSameName []rkSameName `orm:"m2m:rk_same"`
}

type rkNoReference struct {
	ID         int64
	RkPersonID int64
	RkPerson   *rkPerson `orm:"references:Nme"`
}

type rkTwoReferences struct {
	ID         int64
	RkPersonID int64
	RkPerson   *rkPerson `gorm:"foreignKey:RkPersonID,ID;references:ID,Code"`
}

// rkMember has a key of two columns, of which the other models hold one.
type rkMember struct {
	TenantID int64     `gorm:"primaryKey"`
	ID       int64     `gorm:"primaryKey"`
	Visits   []rkVisit `gorm:"foreignKey:MemberID"`
}

type rkVisit struct {
	ID       int64
	MemberID int64
}

type rkMemberCard struct {
	ID       int64
	MemberID int64
	Member   *rkPair `gorm:"foreignKey:MemberID"`
}

type rkPair struct {
	TenantID int64 `gorm:"primaryKey"`
	ID       int64 `gorm:"primaryKey"`
}

type rkPairOwner struct {
	TenantID int64     `orm:"tenant_id,pk"`
	ID       int64     `orm:"id,pk"`
	Visits   []rkVisit `orm:"fk:member_id"`
}

// A key that could be another relation's, or two equal ones, is refused, and so is one that
// holds a part of a composite key.
func TestRelationKeysRefused(t *testing.T) {
	for _, tc := range []struct {
		model any
		want  string
	}{
		{rkClaimed{}, "orm: rkClaimed.Approver (belongs-to rkPerson): no foreign key \"approver_id\" found, and \"rk_person_id\", named after the type, is the key of rkClaimed.RkPerson — add the column or set `orm:\"fk:<col>\"`"},
		{rkClaimedTwice{}, "is the key of rkClaimedTwice."},
		{rkClaimedByTag{}, `rkClaimedByTag.Approver (belongs-to rkPerson): no foreign key "approver_id" found, and "rk_person_id", named after the type, is the key of rkClaimedByTag.Writer`},
		{rkClaimedGorm{}, `is the key of rkClaimedGorm.RkPerson`},
		{rkSameJoin{}, `both keys of the join table "rk_same" are named "pal_id"`},
		{rkSameName{}, `both keys of the join table "rk_same" are named "rk_same_name_id"`},
		{rkNoReference{}, `the referenced column "Nme" is not a column of rkPerson`},
		{rkTwoReferences{}, `names more than one column`},
		{rkMember{}, "orm: rkMember.Visits (rkVisit): type orm_test.rkMember has a composite primary key, of which MemberID holds a part; name the column to refer to in `references:`"},
		{rkMemberCard{}, "orm: rkMemberCard.Member (rkPair): type orm_test.rkPair has a composite primary key, of which MemberID holds a part"},
		{rkPairOwner{}, "orm: rkPairOwner.Visits (has-many rkVisit): type orm_test.rkPairOwner has a composite primary key; a single-column one is required"},
	} {
		if got := relationKeys(reflect.TypeOf(tc.model), ""); !strings.Contains(got, tc.want) {
			t.Errorf("%T: %s\nwant %s", tc.model, cmp.Or(got, "no error"), tc.want)
		}
	}
}
