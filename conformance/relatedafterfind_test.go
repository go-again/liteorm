package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// afLog lists the AfterFind hooks that ran, each with what its row held.
var afLog []string

var errAfterFind = errors.New("this row is refused")

// afTeam is what the loads start from: its own hook ran when it was read.
type afTeam struct {
	ID      int64      `orm:"id,pk"`
	Name    string     `orm:"name,size:40"`
	LeadID  int64      `orm:"lead_id"`
	Lead    *afPerson  // belongs-to
	Members []afPerson `orm:"m2m:af_members,joinfk:team_id,joinref:person_id"`
	Rooms   []*afRoom  `orm:"fk:team_id"`
}

func (m *afTeam) AfterFind(_ context.Context, ev *orm.Event[afTeam]) error {
	afLog = append(afLog, fmt.Sprintf("team %s: lead %v, %d members, %d rooms", m.Name, m.Lead != nil && m.Lead.Shown != "", len(m.Members), len(m.Rooms)))
	return nil
}

// afSecret is what a person embeds: its hook decodes a value where it is, which
// gives garbage when it runs twice over one row.
type afSecret struct {
	Secret []byte `orm:"secret"`
	Shown  string `orm:"-"`
}

func (s *afSecret) AfterFind(ctx context.Context, ev *orm.Event[afSecret]) error {
	if ev.Model != s || ev.Sess == nil {
		return errors.New("the event is not for the row")
	}
	for i := range s.Secret {
		s.Secret[i] ^= 0x15
	}
	s.Shown = string(s.Secret)
	afLog = append(afLog, "person "+s.Shown)
	if s.Shown == "mallory" {
		return errAfterFind
	}
	// A statement of its own: the rows of the load are read by now.
	_, err := query.Select[afPet](ev.Sess).Count(ctx)
	return err
}

type afPerson struct {
	ID int64 `orm:"id,pk"`
	afSecret
	Pets []afPet `orm:"fk:owner_id"`
}

type afPet struct {
	ID      int64  `orm:"id,pk"`
	OwnerID int64  `orm:"owner_id"`
	Name    string `orm:"name,size:40"`
}

func (m *afPet) AfterFind(context.Context, *orm.Event[afPet]) error {
	afLog = append(afLog, "pet "+m.Name)
	return nil
}

// afRoom has no hook.
type afRoom struct {
	ID     int64 `orm:"id,pk"`
	TeamID int64 `orm:"team_id"`
}

func (afTeam) TableName() string   { return "af_teams" }
func (afPerson) TableName() string { return "af_people" }
func (afPet) TableName() string    { return "af_pets" }
func (afRoom) TableName() string   { return "af_rooms" }

func afEncode(s string) afSecret {
	b := []byte(s)
	for i := range b {
		b[i] ^= 0x15
	}
	return afSecret{Secret: b}
}

// TestRelatedAfterFind: a load runs the AfterFind hook of the rows it reads, a row's own
// relations first, once for each row whatever the number of its parents, and none for the
// rows it was given. An error of one fails the load.
func TestRelatedAfterFind(t *testing.T) {
	ctx := t.Context()
	// One connection: a hook that asks for a second one while a load holds it would hang.
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "af.db"), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1})) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"af_members", "af_rooms", "af_pets", "af_people", "af_teams"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(orm.AutoMigrateAll(ctx, b.db, []any{afTeam{}, afPerson{}, afPet{}, afRoom{}}))
			var people [3]afPerson
			for i, name := range []string{"ann", "bob", "mallory"} {
				people[i].afSecret = afEncode(name)
				must(orm.NewRepo[afPerson](b.db).Create(ctx, &people[i]))
			}
			ann, bob, mallory := &people[0], &people[1], &people[2]
			must(orm.NewRepo[afPet](b.db).Create(ctx, &afPet{OwnerID: ann.ID, Name: "rex"}))
			must(orm.NewRepo[afPet](b.db).Create(ctx, &afPet{OwnerID: bob.ID, Name: "tom"}))
			for _, name := range []string{"red", "blue"} { // both led by ann
				team := afTeam{Name: name, LeadID: ann.ID}
				must(orm.NewRepo[afTeam](b.db).Create(ctx, &team))
				must(orm.NewRepo[afRoom](b.db).Create(ctx, &afRoom{TeamID: team.ID}))
				must(orm.Attach(ctx, b.db, &team, "Members", ann, bob))
			}
			read := func() []afTeam {
				t.Helper()
				teams, err := query.Select[afTeam](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
				must(err)
				afLog = nil
				return teams
			}
			ran := func(what string, want ...string) {
				t.Helper()
				if !slices.Equal(afLog, want) {
					t.Errorf("%s ran %q, want %q", what, afLog, want)
				}
				afLog = nil
			}

			teams := read()
			must(orm.Load[afTeam, afPerson](ctx, b.db, teams, "Lead"))
			ran("Load of a belongs-to", "person ann")
			if teams[0].Lead == teams[1].Lead || teams[0].Lead.Shown != "ann" || teams[1].Lead.Shown != "ann" {
				t.Errorf("leads %+v and %+v, want a finished row each", teams[0].Lead, teams[1].Lead)
			}
			teams = read()
			must(orm.Load[afTeam, afPerson](ctx, b.db, teams, "Members", orm.LoadOrderBy(query.RawOrderTerm("af_people.id"))))
			ran("Load of a many-to-many", "person ann", "person bob")
			must(orm.Load[afTeam, afRoom](ctx, b.db, teams, "Rooms"))
			ran("Load of a model without the hook")

			teams = read()
			must(orm.LoadPath(ctx, b.db, teams, "Members.Pets", orm.LoadOrderBy(query.Asc(query.Col[int64]("id")))))
			ran("LoadPath", "pet rex", "pet tom", "person ann", "person bob")
			for _, team := range teams {
				if len(team.Members) != 2 || team.Members[0].Shown == "" || len(team.Members[0].Pets) != 1 {
					t.Errorf("team %s has %+v", team.Name, team.Members)
				}
			}
			// What one parent does to its row and the rows below it stays with that parent.
			teams[0].Members[0].Shown, teams[0].Members[0].Pets[0].Name = "x", "x"
			if m := teams[1].Members[0]; m.Shown == "x" || m.Pets[0].Name == "x" {
				t.Errorf("a row with two parents is shared: %+v", m)
			}

			// In a transaction the hook runs in it, and the rows given run no hook again.
			teams = read()
			must(liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				return orm.NewPreloader[afTeam](tx).With("Lead.Pets").With("Rooms").Load(ctx, teams)
			}))
			ran("Preloader", "pet rex", "person ann")
			if teams[1].Lead.Pets[0].Name != "rex" || len(teams[1].Rooms) != 1 {
				t.Errorf("loaded %+v", teams[1])
			}

			// An error of a hook is the load's, and the row it refused is on no parent.
			bad := afTeam{Name: "bad", LeadID: mallory.ID}
			must(orm.NewRepo[afTeam](b.db).Create(ctx, &bad))
			teams = read()
			if err := orm.Load[afTeam, afPerson](ctx, b.db, teams, "Lead"); !errors.Is(err, errAfterFind) || teams[2].Lead != nil {
				t.Errorf("Load with a hook that fails: %v, lead %+v", err, teams[2].Lead)
			}
			if err := orm.LoadPath(ctx, b.db, teams, "Lead.Pets"); !errors.Is(err, errAfterFind) {
				t.Errorf("LoadPath with a hook that fails: %v", err)
			}
		})
	}
}
