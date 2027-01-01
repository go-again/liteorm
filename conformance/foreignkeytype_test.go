package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
)

// The parents whose tables another program made, with keys of other types than the models'.

type kyTeam struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (kyTeam) TableName() string { return "ky_teams" }

type kyLabel struct {
	ID   string `orm:"id,pk,size:64"`
	Name string `orm:"name,size:40"`
}

func (kyLabel) TableName() string { return "ky_labels" }

// kyMember is made by LiteORM, with a constraint on one of its relations to a team.
type kyMember struct {
	ID       int64
	TeamID   int64    `orm:"team_id"`
	Team     *kyTeam  `orm:"fk:team_id,ondelete:cascade"`
	FormerID *int64   `orm:"former_id"`
	Former   *kyTeam  `orm:"fk:former_id"`
	LabelID  *string  `orm:"label_id,size:64"`
	Label    *kyLabel `orm:"fk:label_id,constraint"`

	Teams []*kyTeam `orm:"m2m:ky_member_teams,joinfk:member_id,joinref:team_id,constraint"`
}

func (kyMember) TableName() string { return "ky_members" }

// kyBare is kyMember before it had relations.
type kyBare struct {
	ID int64
}

func (kyBare) TableName() string { return "ky_members" }

// kySmall has a counted key of 32 bits, which Postgres makes one of 64.
type kySmall struct {
	ID int32
}

func (kySmall) TableName() string { return "ky_teams" }

type kySmallChild struct {
	ID       int32
	ParentID int32    `orm:"parent_id"`
	Parent   *kySmall `orm:"fk:parent_id,constraint"`
}

func (kySmallChild) TableName() string { return "ky_members" }

// TestForeignKeyToOwnKey: a new column that refers to a key LiteORM made is as the model has
// it, so Diff has nothing to report.
func TestForeignKeyToOwnKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"ky_member_teams", "ky_members", "ky_teams", "ky_labels"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{kySmall{}, kySmallChild{}}); err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[kySmallChild](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff of new tables: %+v, %v", ch, err)
			}
		})
	}
}

// TestForeignKeyHasLiveKeyType: a column that AutoMigrate makes for a foreign key constraint
// has the type that the key it refers to has in the database, whatever the model says, or the
// servers refuse the constraint. A relation without one leaves the column as the model has it.
func TestForeignKeyHasLiveKeyType(t *testing.T) {
	ctx := context.Background()
	tables := []string{"ky_member_teams", "ky_members", "ky_teams", "ky_labels"}
	for _, b := range liveBackends(t) {
		label, num, plain := "CHAR(36)", "INT", "bigint"
		switch b.id {
		case conformance.BackendPostgres:
			label, num = "UUID", "INTEGER"
		case conformance.BackendMSSQL:
			label = "VARCHAR(36)"
		case conformance.BackendSQLite:
			label, num, plain = "TEXT", "INTEGER", "INTEGER"
		}
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			start := func(t *testing.T) {
				dropTables(t, b.db, tables...)
				mustExec(t, b.db, "CREATE TABLE ky_teams (id "+num+" NOT NULL PRIMARY KEY, name VARCHAR(40) NOT NULL)")
				mustExec(t, b.db, "CREATE TABLE ky_labels (id "+label+" NOT NULL PRIMARY KEY, name VARCHAR(40) NOT NULL)")
				mustExec(t, b.db, "INSERT INTO ky_teams (id, name) VALUES (7, 'seven')")
				mustExec(t, b.db, "INSERT INTO ky_labels (id, name) VALUES ('5f0c0f2e-7d2b-4d0c-9a51-3d8f3f6f1c11', 'red')")
			}
			typesOf := func(t *testing.T, table string) map[string]string {
				cols, err := orm.IntrospectColumnTypes(ctx, b.db, table)
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				for _, c := range cols {
					name, _, _ := strings.Cut(c.Type, "(")
					out[c.Name] = strings.ToLower(name)
				}
				return out
			}
			check := func(t *testing.T) {
				t.Helper()
				teams, labels, members, joins := typesOf(t, "ky_teams"), typesOf(t, "ky_labels"), typesOf(t, "ky_members"), typesOf(t, "ky_member_teams")
				for what, got := range map[string][2]string{
					"team_id":               {members["team_id"], teams["id"]},
					"label_id":              {members["label_id"], labels["id"]},
					"former_id":             {members["former_id"], strings.ToLower(plain)},
					"team_id of the join":   {joins["team_id"], teams["id"]},
					"member_id of the join": {joins["member_id"], members["id"]},
				} {
					if got[0] != got[1] {
						t.Errorf("the column %s is %s, want %s", what, got[0], got[1])
					}
				}
				label := "5f0c0f2e-7d2b-4d0c-9a51-3d8f3f6f1c11"
				m := &kyMember{TeamID: 7, LabelID: &label}
				repo := orm.NewRepo[kyMember](b.db)
				if err := repo.Create(ctx, m); err != nil {
					t.Fatal(err)
				}
				if err := orm.Attach(ctx, b.db, m, "Teams", &kyTeam{ID: 7}); err != nil {
					t.Fatal(err)
				}
				got, err := repo.Preload("Team").Preload("Label").Preload("Teams").Get(ctx, m.ID)
				if err != nil || got.Team == nil || got.Team.ID != 7 || got.Label == nil || got.Label.Name != "red" || len(got.Teams) != 1 {
					t.Errorf("the member with its relations: %+v, %v", got, err)
				}
				if err := orm.AutoMigrate[kyMember](ctx, b.db); err != nil {
					t.Errorf("the second run: %v", err)
				}
			}
			t.Run("new table", func(t *testing.T) {
				start(t)
				if err := orm.AutoMigrate[kyMember](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				check(t)
			})
			if b.id == conformance.BackendSQLite { // takes no constraint for a table that exists
				return
			}
			t.Run("added columns", func(t *testing.T) {
				start(t)
				if err := orm.AutoMigrate[kyBare](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				if err := orm.AutoMigrate[kyMember](ctx, b.db, orm.WithMissingForeignKeys()); err != nil {
					t.Fatal(err)
				}
				check(t)
			})
			t.Run("script", func(t *testing.T) {
				start(t)
				if err := orm.AutoMigrate[kyBare](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				up, _, err := orm.GenerateMigration[kyMember](ctx, b.db)
				if err != nil {
					t.Fatal(err)
				}
				runLines(t, b.db, up)
				if err := orm.AutoMigrate[kyMember](ctx, b.db, orm.WithMissingForeignKeys()); err != nil {
					t.Fatalf("%v\n%s", err, up)
				}
				check(t)
			})
		})
	}
}
