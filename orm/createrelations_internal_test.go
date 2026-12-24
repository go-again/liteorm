package orm

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

type crTeam struct {
	ID      int64
	Name    string
	LeadID  int64     `orm:"lead_id"`
	Lead    *crUser   `orm:"fk:lead_id"`
	Admins  []*crUser `orm:"m2m:cr_admins"`
	Members []*crUser `orm:"fk:team_id"`
	Rooms   []crRoom  `orm:"fk:team_id"`
	Badge   crBadge   `orm:"fk:team_id"`
}

type crUser struct {
	ID     int64
	TeamID int64    `orm:"team_id"`
	Pets   []*crPet `orm:"fk:user_id"`
}

type crRoom struct {
	ID       int64
	TeamID   int8 `orm:"team_id"`
	KeeperID int64
	Keeper   *crUser  `orm:"fk:keeper_id"`
	Pets     []*crPet `orm:"fk:room_id"`
}

type crPet struct {
	ID     int64
	UserID int64 `orm:"user_id"`
	RoomID int64 `orm:"room_id"`
}

type crBadge struct {
	ID     int64
	TeamID int64 `orm:"team_id"`
	Color  string
}

type crCoded struct {
	Code  string   `orm:"code,pk"`
	Rooms []crRoom `orm:"fk:team_id"`
}

type crLocked struct {
	ID    int64
	Notes []crNote `orm:"fk:locked_id"`
}

type crNote struct {
	ID       int64
	LockedID int64 `orm:"locked_id,readonly"`
}

// idSession records the statements it is handed and gives each insert the next key.
type idSession struct {
	recordSession
	next int64
}

func (s *idSession) ExecContext(ctx context.Context, q string, args ...any) (liteorm.Result, error) {
	_, _ = s.recordSession.ExecContext(ctx, q, args...)
	s.next++
	return idResult(s.next), nil
}

type idResult int64

func (idResult) RowsAffected() int64            { return 1 }
func (r idResult) LastInsertId() (int64, error) { return int64(r), nil }

// TestCreateWithRelationsChecks: what the values alone show to be wrong is an error
// before any statement.
func TestCreateWithRelationsChecks(t *testing.T) {
	ctx := context.Background()
	sess := &idSession{recordSession: recordSession{d: sqlgen.MySQL}}
	teams := NewRepo[crTeam](sess)
	user := &crUser{}
	team := &crTeam{}
	team.Members = []*crUser{{Pets: []*crPet{{}, {}}}}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"nil model":      {teams.CreateWithRelations(ctx, nil), "orm: CreateWithRelations"},
		"nil element":    {teams.CreateWithRelations(ctx, &crTeam{Members: []*crUser{{}, nil}}), "crTeam.Members[1]: nil *orm.crUser"},
		"nil grandchild": {teams.CreateWithRelations(ctx, &crTeam{Members: []*crUser{{Pets: []*crPet{nil}}}}), "crTeam.Members[0].Pets[0]: nil"},
		"belongs-to":     {teams.CreateWithRelations(ctx, &crTeam{Lead: user}), "crTeam.Lead: a belongs-to is not followed, and its foreign key LeadID is zero"},
		"child's belongs-to": {teams.CreateWithRelations(ctx, &crTeam{Rooms: []crRoom{{}, {Keeper: user}}}),
			"crTeam.Rooms[1].Keeper: a belongs-to is not followed"},
		"twice in one field": {teams.CreateWithRelations(ctx, &crTeam{Members: []*crUser{user, user}}), "crTeam.Members[1]: this crUser is in the graph already"},
		"two owners": {teams.CreateWithRelations(ctx, func() *crTeam {
			pet := &crPet{}
			return &crTeam{Members: []*crUser{{Pets: []*crPet{pet}}}, Rooms: []crRoom{{Pets: []*crPet{pet}}}}
		}()), "crTeam.Rooms[0].Pets[0]: this crPet is in the graph already"},
		"key of another type":     {NewRepo[crCoded](sess).CreateWithRelations(ctx, &crCoded{Code: "x", Rooms: []crRoom{{}}}), "crCoded.Rooms[0]: field TeamID: a int8 cannot hold the string key x"},
		"foreign key not written": {NewRepo[crLocked](sess).CreateWithRelations(ctx, &crLocked{Notes: []crNote{{}}}), `crLocked.Notes[0]: an insert doesn't write the foreign key "locked_id"`},
		"Select":                  {teams.Select("Name").CreateWithRelations(ctx, &crTeam{}), "use Omit"},
		"nested Omit":             {teams.Omit("Members.Pets").CreateWithRelations(ctx, team), `no field or column "Members.Pets"`},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, tc.err, tc.want)
		}
	}
	if len(sess.stmts) > 0 {
		t.Errorf("ran %q", sess.stmts)
	}
}

var insertedTable = regexp.MustCompile("INSERT (?:IGNORE )?INTO `([a-z_]+)`")

// tables returns the table of each statement s ran.
func (s *idSession) tables() []string {
	var out []string
	for _, q := range s.stmts {
		if m := insertedTable.FindStringSubmatch(q); m != nil {
			out = append(out, m[1])
		} else {
			out = append(out, q)
		}
	}
	return out
}

// TestCreateWithRelationsOrder: the rows go level by level, in the order of the fields,
// and the junction rows after them. A struct that is a child in one field and a
// many-to-many target in another is inserted as the child, whichever comes first.
func TestCreateWithRelationsOrder(t *testing.T) {
	ctx := context.Background()
	sess := &idSession{recordSession: recordSession{d: sqlgen.MySQL}}
	admin, outsider := &crUser{Pets: []*crPet{{}}}, &crUser{}
	team := &crTeam{
		Name: "t", LeadID: 9, Lead: &crUser{ID: 9},
		Admins:  []*crUser{admin, outsider},
		Members: []*crUser{{}, admin},
		Rooms:   []crRoom{{Pets: []*crPet{{}}}},
		Badge:   crBadge{Color: "red"},
	}
	if err := NewRepo[crTeam](sess).CreateWithRelations(ctx, team); err != nil {
		t.Fatal(err)
	}
	want := []string{"cr_team", "cr_user", "cr_user", "cr_user", "cr_room", "cr_badge", "cr_pet", "cr_pet", "cr_admins", "cr_admins"}
	if got := sess.tables(); !slices.Equal(got, want) {
		t.Errorf("wrote %q, want %q", got, want)
	}
	if outsider.TeamID != 0 || admin.TeamID != team.ID || admin.Pets[0].UserID != admin.ID || team.Badge.TeamID != team.ID {
		t.Errorf("outsider %+v, admin %+v, badge %+v", outsider, admin, team.Badge)
	}
	if got := sess.args[8]; got[0] != team.ID || got[1] != admin.ID {
		t.Errorf("first link %v, want %d and %d", got, team.ID, admin.ID)
	}

	// A key that only turns out not to fit once it is generated.
	sess.next = 299
	room := &crTeam{Rooms: []crRoom{{}}}
	err := NewRepo[crTeam](sess).CreateWithRelations(ctx, room)
	if err == nil || !strings.Contains(err.Error(), "crTeam.Rooms[0]: field TeamID: a int8 cannot hold the int64 key 300") {
		t.Errorf("err = %v", err)
	}
}

// TestCreateHooksOf: a method is a hook only with the signature of its interface, for
// the model's own type.
func TestCreateHooksOf(t *testing.T) {
	h := createHooksOf(reflect.TypeFor[hkRight]())
	if !h.beforeCreate.IsValid() || !h.afterSave.IsValid() || h.beforeSave.IsValid() || h.afterCreate.IsValid() {
		t.Errorf("hooks of hkRight: %+v", h)
	}
	if got, want := hooksFor[hkRight](), (hookFlags{beforeCreate: true, afterSave: true}); got != want {
		t.Errorf("hooksFor = %+v, want %+v", got, want)
	}
	if h := createHooksOf(reflect.TypeFor[hkPromoted]()); h.event != nil || hooksFor[hkPromoted]() != (hookFlags{}) {
		t.Errorf("an embedded struct's hooks count: %+v", h)
	}
}

type hkRight struct{ ID int64 }

func (*hkRight) BeforeCreate(context.Context, *Event[hkRight]) error { return nil }
func (hkRight) AfterSave(context.Context, *Event[hkRight]) error     { return nil }
func (*hkRight) BeforeSave(context.Context) error                    { return nil }
func (*hkRight) AfterCreate(context.Context, *Event[crUser]) error   { return nil }

type hkPromoted struct{ hkRight }
