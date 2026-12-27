package conformance_test

import (
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

type stTeam struct {
	ID      int64      `orm:"id,pk,noauto"`
	Members []stMember `orm:"fk:team_id"`
}

func (stTeam) TableName() string { return "st_teams" }

type stMember struct {
	ID      int64     `orm:"id,pk,noauto"`
	TeamID  *int64    `orm:"team_id"`
	Created time.Time `orm:"created,autocreatetime"`
	Updated time.Time `orm:"updated,autoupdatetime"`
	Millis  int64     `orm:"millis,autoupdatetime:milli"`
}

func (stMember) TableName() string { return "st_members" }

// TestAssociationStamps: an association method stamps the autoupdatetime columns of the
// targets' rows that it writes and of their structs, and those of no other.
func TestAssociationStamps(t *testing.T) {
	ctx := t.Context()
	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	later := start.Add(time.Hour)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"st_members", "st_teams"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			now := start
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrateAll(ctx, db, []any{stTeam{}, stMember{}}); err != nil {
				t.Fatal(err)
			}
			one, two := int64(1), int64(2)
			type call func(*orm.Association[stTeam, stMember], []*stMember) error
			// Members 1 and 2 are in team 1, member 3 is in team 2 and member 4 in none.
			for name, c := range map[string]struct {
				run     call
				written []int64 // the members whose rows and structs are stamped
				rows    []int64 // those of whom only the row is
			}{
				"Attach":  {func(a *orm.Association[stTeam, stMember], m []*stMember) error { return a.Attach(ctx, m[2], m[3]) }, []int64{3, 4}, nil},
				"Detach":  {func(a *orm.Association[stTeam, stMember], m []*stMember) error { return a.Detach(ctx, m[0], m[2]) }, []int64{1}, nil},
				"Replace": {func(a *orm.Association[stTeam, stMember], m []*stMember) error { return a.Replace(ctx, m[1], m[3]) }, []int64{4}, []int64{1}},
				"Replace with the same": {func(a *orm.Association[stTeam, stMember], m []*stMember) error {
					return a.Replace(ctx, m[0], m[1])
				}, nil, nil},
				"Clear": {func(a *orm.Association[stTeam, stMember], _ []*stMember) error { return a.Clear(ctx) }, nil, []int64{1, 2}},
			} {
				t.Run(name, func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM st_members", "DELETE FROM st_teams")
					now = start
					team := stTeam{ID: 1}
					if err := orm.NewRepo[stTeam](db).CreateMany(ctx, []*stTeam{&team, {ID: 2}}, 0); err != nil {
						t.Fatal(err)
					}
					members := []*stMember{{ID: 1, TeamID: &one}, {ID: 2, TeamID: &one}, {ID: 3, TeamID: &two}, {ID: 4}}
					if err := orm.NewRepo[stMember](db).CreateMany(ctx, members, 0); err != nil {
						t.Fatal(err)
					}
					now = later
					a, err := orm.AssociationOf[stTeam, stMember](db, &team, "Members")
					if err != nil {
						t.Fatal(err)
					}
					if err := c.run(a, members); err != nil {
						t.Fatal(err)
					}
					check := func(what string, m *stMember, stamped bool) {
						t.Helper()
						want := start
						if stamped {
							want = later
						}
						if !m.Updated.Equal(want) || m.Millis != want.UnixMilli() || !m.Created.Equal(start) {
							t.Errorf("%s of member %d: created %v, updated %v, millis %d; want it updated at %v", what, m.ID, m.Created, m.Updated, m.Millis, want)
						}
					}
					for _, m := range members {
						row, err := orm.NewRepo[stMember](db).Get(ctx, m.ID)
						if err != nil {
							t.Fatal(err)
						}
						check("the struct", m, slices.Contains(c.written, m.ID))
						check("the row", &row, slices.Contains(c.written, m.ID) || slices.Contains(c.rows, m.ID))
						if (row.TeamID == nil) != (m.TeamID == nil) && !slices.Contains(c.rows, m.ID) || row.TeamID != nil && m.TeamID != nil && *row.TeamID != *m.TeamID {
							t.Errorf("member %d: the struct has the team %v, the row %v", m.ID, m.TeamID, row.TeamID)
						}
					}
				})
			}
		})
	}
}
