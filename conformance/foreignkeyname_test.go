package conformance_test

import (
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type (
	fknUser struct {
		ID    int64
		Cards []fknCard `gorm:"foreignKey:UserID"`
		Notes []fknNote `gorm:"foreignKey:OwnerID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
		Badge *fknBadge `gorm:"foreignKey:UserID;constraint:fkn_from_user,OnDelete:CASCADE"`
		Teams []fknTeam `gorm:"many2many:fkn_user_teams;constraint:fkn_unused,OnDelete:CASCADE"`
	}
	fknTeam struct {
		ID int64
	}
	fknCard struct {
		ID     int64
		UserID int64
		User   *fknUser `gorm:"constraint:fkn_from_card,OnDelete:CASCADE"`
	}
	fknNote struct {
		ID, OwnerID int64
	}
	fknBadge struct {
		ID     int64
		UserID int64
		User   *fknUser `gorm:"constraint:fkn_from_badge,OnDelete:CASCADE"`
	}
	fknPost struct {
		ID         int64
		TLSOwnerID *int64   `gorm:"column:tls_owner_id"`
		TLSOwner   *fknUser `gorm:"constraint:fkn_no_name"` // without a comma it is no name
		ReviewerID *int64
		Reviewer   *fknUser `gorm:"constraint:fkn-reviewer,OnDelete:NO ACTION"`
		EditorID   *int64
		Editor     *fknUser `orm:"fk:editor_id,constraint:fk"`
	}
	fknNode struct {
		ID       int64
		ParentID *int64
		Parent   *fknNode  `gorm:"constraint:OnDelete:NO ACTION"`
		Children []fknNode `gorm:"foreignKey:ParentID"`
	}
	fknFriend struct {
		ID      int64
		Friends []fknFriend `gorm:"many2many:fkn_friendships;constraint:OnDelete:NO ACTION"`
	}
	// The names of the first three constraints have 63, 64 and 65 characters.
	fknLong struct {
		ID                          int64
		AbcdefghijklmnopqrstuvwID   *int64
		Abcdefghijklmnopqrstuvw     *fknUser `gorm:"constraint:OnDelete:NO ACTION"`
		AbcdefghijklmnopqrstuvwxID  *int64
		Abcdefghijklmnopqrstuvwx    *fknUser `gorm:"constraint:OnDelete:NO ACTION"`
		AbcdefghijklmnopqrstuvwxyID *int64
		Abcdefghijklmnopqrstuvwxy   *fknUser `gorm:"constraint:OnDelete:NO ACTION"`
	}
)

func (fknUser) TableName() string   { return "fkn_users" }
func (fknTeam) TableName() string   { return "fkn_teams" }
func (fknCard) TableName() string   { return "fkn_cards" }
func (fknNote) TableName() string   { return "fkn_notes" }
func (fknBadge) TableName() string  { return "fkn_badges" }
func (fknPost) TableName() string   { return "fkn_posts" }
func (fknNode) TableName() string   { return "fkn_nodes" }
func (fknFriend) TableName() string { return "fkn_friends" }
func (fknLong) TableName() string   { return fknLongTable }

const fknLongTable = "fkn_a_table_with_quite_a_long_name_s"

var (
	fknModels = []any{fknUser{}, fknTeam{}, fknCard{}, fknNote{}, fknBadge{}, fknPost{}, fknNode{}, fknFriend{}, fknLong{}}
	fknTables = []string{"fkn_user_teams", "fkn_friendships", "fkn_friends", fknLongTable, "fkn_nodes", "fkn_posts", "fkn_badges", "fkn_notes", "fkn_cards", "fkn_teams", "fkn_users"}
)

// gormForeignKeyNames are the names GORM gives the constraints of fknModels, by table and
// column, where the database keeps limit characters of a name.
func gormForeignKeyNames(limit int) map[string]string {
	names := map[string]string{
		"fkn_cards.user_id":             "fk_fkn_users_cards",
		"fkn_notes.owner_id":            "fk_fkn_users_notes",
		"fkn_badges.user_id":            "fkn_from_user",
		"fkn_user_teams.fkn_user_id":    "fk_fkn_user_teams_fkn_user",
		"fkn_user_teams.fkn_team_id":    "fk_fkn_user_teams_fkn_team",
		"fkn_posts.tls_owner_id":        "fk_fkn_posts_tls_owner",
		"fkn_posts.reviewer_id":         "fkn-reviewer",
		"fkn_posts.editor_id":           "fk_fkn_posts_editor",
		"fkn_nodes.parent_id":           "fk_fkn_nodes_children",
		"fkn_friendships.fkn_friend_id": "fk_fkn_friendships_fkn_friend",
		"fkn_friendships.friend_id":     "fk_fkn_friendships_friends",

		fknLongTable + ".abcdefghijklmnopqrstuvw_id":   "fk_fkn_a_table_with_quite_a_long_name_s_abcdefghijklmnopqrstuvw",
		fknLongTable + ".abcdefghijklmnopqrstuvwx_id":  "fk_fkn_a_table_with_quite_a_long_name_s_abcdefghijklmnopqrstuvwx",
		fknLongTable + ".abcdefghijklmnopqrstuvwxy_id": "fk_fkn_a_table_with_quite_a_long_name_s_abcdefghijklmnop0f64b88e",
	}
	if limit == 63 {
		names[fknLongTable+".abcdefghijklmnopqrstuvwx_id"] = "fk_fkn_a_table_with_quite_a_long_name_s_abcdefghijklmnob5b6efaf"
		names[fknLongTable+".abcdefghijklmnopqrstuvwxy_id"] = "fk_fkn_a_table_with_quite_a_long_name_s_abcdefghijklmno0f64b88e"
	}
	return names
}

// sqliteForeignKey finds the constraints, named or not, in the CREATE TABLE that SQLite keeps.
var sqliteForeignKey = regexp.MustCompile(`(?:CONSTRAINT "([^"]*)" )?FOREIGN KEY \("([^"]*)"\)`)

// foreignKeyNames returns the names of the live constraints on tables fkn_…, by table and
// column; on SQLite the name of one without is "".
func foreignKeyNames(t *testing.T, b liveDB) map[string]string {
	t.Helper()
	var q string
	switch b.id {
	case conformance.BackendSQLite:
		q = `SELECT name AS tbl, '' AS col, sql AS name FROM sqlite_master WHERE type = 'table' AND name LIKE 'fkn%'`
	case conformance.BackendPostgres:
		q = `SELECT c.conrelid::regclass::text AS tbl, a.attname AS col, c.conname AS name FROM pg_constraint c
			JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
			WHERE c.contype = 'f' AND c.conrelid::regclass::text LIKE 'fkn%'`
	case conformance.BackendMSSQL:
		q = `SELECT OBJECT_NAME(f.parent_object_id) AS tbl, COL_NAME(k.parent_object_id, k.parent_column_id) AS col, f.name AS name
			FROM sys.foreign_keys f JOIN sys.foreign_key_columns k ON k.constraint_object_id = f.object_id
			WHERE OBJECT_NAME(f.parent_object_id) LIKE 'fkn%'`
	default:
		q = `SELECT TABLE_NAME AS tbl, COLUMN_NAME AS col, CONSTRAINT_NAME AS name FROM information_schema.KEY_COLUMN_USAGE
			WHERE TABLE_SCHEMA = DATABASE() AND REFERENCED_TABLE_NAME IS NOT NULL AND TABLE_NAME LIKE 'fkn%'`
	}
	rows, err := query.Raw[struct{ Tbl, Col, Name string }](t.Context(), b.db, q)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if b.id != conformance.BackendSQLite {
			out[r.Tbl+"."+r.Col] = r.Name
			continue
		}
		for _, m := range sqliteForeignKey.FindAllStringSubmatch(r.Name, -1) {
			out[r.Tbl+"."+m[2]] = m[1]
		}
	}
	return out
}

// TestForeignKeysHaveGormNames: under GormNaming a constraint has the name GORM gives it, so
// that a migration written for GORM's finds it to drop. A dropped one isn't made again.
func TestForeignKeysHaveGormNames(t *testing.T) {
	useGormNaming(t)
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "fkn.db"), log.options()...) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, fknTables...)
			t.Cleanup(func() { dropTables(t, db, fknTables...) })
			limit := 64
			if l, ok := db.Dialect().(dialect.IdentifierLimiter); ok {
				limit = l.MaxIdentifierBytes()
			}
			want := gormForeignKeyNames(limit)
			for run := range 2 {
				log.logged.Reset()
				if err := orm.AutoMigrateAll(ctx, db, fknModels); err != nil {
					t.Fatalf("run %d: %v", run+1, err)
				}
				if got := foreignKeyNames(t, b); !maps.Equal(got, want) {
					t.Fatalf("run %d: constraints\n%v, want\n%v", run+1, got, want)
				}
				if strings.Contains(log.logged.String(), "foreign key") {
					t.Errorf("run %d logged %s", run+1, log.logged.String())
				}
			}
			if b.id == conformance.BackendSQLite { // which has no DROP CONSTRAINT
				return
			}
			for _, key := range []string{"fkn_cards.user_id", "fkn_nodes.parent_id", "fkn_user_teams.fkn_team_id", fknLongTable + ".abcdefghijklmnopqrstuvwxy_id"} {
				table, _, _ := strings.Cut(key, ".")
				execAll(t, db, "ALTER TABLE "+table+" DROP "+foreignKeyWord(b)+" "+want[key])
				delete(want, key)
			}
			if err := orm.AutoMigrateAll(ctx, db, fknModels); err != nil {
				t.Fatal(err)
			}
			if got := foreignKeyNames(t, b); !maps.Equal(got, want) {
				t.Errorf("after four DROP CONSTRAINT: constraints\n%v, want\n%v", got, want)
			}
		})
	}
}

// foreignKeyWord is what DROP needs before the constraint's name: older MySQL versions know no
// DROP CONSTRAINT.
func foreignKeyWord(b liveDB) string {
	if b.id == conformance.BackendMySQL {
		return "FOREIGN KEY"
	}
	return "CONSTRAINT"
}

// TestForeignKeysOfOtherNamesStay: constraints that exist under other names, here those of the
// default naming, are matched by definition: none is renamed, added or reported.
func TestForeignKeysOfOtherNamesStay(t *testing.T) {
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "fkn.db"), log.options()...) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, fknTables...)
			t.Cleanup(func() { dropTables(t, db, fknTables...) })
			if err := orm.AutoMigrateAll(ctx, db, fknModels); err != nil {
				t.Fatal(err)
			}
			before := foreignKeyNames(t, b)
			gorms := gormForeignKeyNames(64)
			if len(before) != len(gorms) {
				t.Fatalf("%d constraints, want %d: %v", len(before), len(gorms), before)
			}
			for key, name := range before {
				if strings.HasPrefix(name, "fk_") || strings.HasPrefix(name, "fkn_from") || strings.HasPrefix(name, "fkn-") {
					t.Errorf("without GormNaming the constraint of %s is named %s", key, name)
				}
			}
			useGormNaming(t)
			log.logged.Reset()
			if err := orm.AutoMigrateAll(ctx, db, fknModels); err != nil {
				t.Fatal(err)
			}
			if after := foreignKeyNames(t, b); !maps.Equal(before, after) {
				t.Errorf("GormNaming changed the constraints\n%v to\n%v", before, after)
			}
			if strings.Contains(log.logged.String(), "foreign key") {
				t.Errorf("logged %s", log.logged.String())
			}
		})
	}
}

// TestWithForeignKeysHasGormNames: the constraints of relations without a tag have the names too.
func TestWithForeignKeysHasGormNames(t *testing.T) {
	useGormNaming(t)
	type fknLine struct {
		ID, OrderID, TeamID int64
		Order               *fknTeam
		Team                *fknTeam `gorm:"constraint:-"`
	}
	b := liveDB{id: conformance.BackendSQLite, db: openSQLite(t)}
	if err := orm.AutoMigrateAll(t.Context(), b.db, []any{fknTeam{}, fknLine{}}, orm.WithForeignKeys()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"fkn_lines.order_id": "fk_fkn_lines_order"}
	if got := foreignKeyNames(t, b); !maps.Equal(got, want) {
		t.Errorf("constraints %v, want %v", got, want)
	}
}
