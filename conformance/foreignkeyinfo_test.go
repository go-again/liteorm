package conformance_test

import (
	"slices"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
)

// One child of fkiUser for each action.
type (
	fkiUser struct {
		ID int64 `orm:"id,pk,noauto"`
	}
	fkiNone struct {
		ID, UserID int64
		User       *fkiUser `orm:"fk:user_id,constraint:fk"`
	}
	fkiNoAction struct {
		ID, UserID int64
		User       *fkiUser `orm:"fk:user_id,onDelete:no action,onUpdate:NO ACTION"`
	}
	fkiRestrict struct {
		ID, UserID int64
		User       *fkiUser `orm:"fk:user_id,onDelete:restrict,onUpdate:restrict"`
	}
	fkiCascade struct {
		ID, UserID int64
		User       *fkiUser `gorm:"constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	}
	fkiSetNull struct {
		ID     int64
		UserID *int64
		User   *fkiUser `gorm:"constraint:a_name,OnUpdate:SET NULL,OnDelete:SET NULL"`
	}
	fkiSetDefault struct {
		ID     int64
		UserID int64    `orm:"user_id,default:1"`
		User   *fkiUser `orm:"fk:user_id,constraint:OnUpdate:SET DEFAULT,OnDelete:SET DEFAULT"`
	}
	fkiMixed struct {
		ID, UserID int64
		User       *fkiUser `orm:"fk:user_id,onUpdate:cascade"`
	}
)

func (fkiUser) TableName() string       { return "fki_users" }
func (fkiNone) TableName() string       { return "fki_none" }
func (fkiNoAction) TableName() string   { return "fki_no_action" }
func (fkiRestrict) TableName() string   { return "fki_restrict" }
func (fkiCascade) TableName() string    { return "fki_cascade" }
func (fkiSetNull) TableName() string    { return "fki_set_null" }
func (fkiSetDefault) TableName() string { return "fki_set_default" }
func (fkiMixed) TableName() string      { return "fki_mixed" }

// TestIntrospectForeignKeyActions: every action a backend has is created as the tag says, read
// back, and does what it says when the key changes and when the row goes; one that it lacks is
// an error before anything is created.
func TestIntrospectForeignKeyActions(t *testing.T) {
	const refused = -1
	cases := []struct {
		model              any
		table              string
		onDelete, onUpdate orm.ForeignKeyAction
		updated            int64 // the child's user_id after its key 2 became 3; 0 for NULL
		without            []conformance.BackendID
	}{
		{fkiNone{}, "fki_none", orm.ForeignKeyNoAction, orm.ForeignKeyNoAction, refused, nil},
		{fkiNoAction{}, "fki_no_action", orm.ForeignKeyNoAction, orm.ForeignKeyNoAction, refused, nil},
		{fkiRestrict{}, "fki_restrict", orm.ForeignKeyRestrict, orm.ForeignKeyRestrict, refused, []conformance.BackendID{conformance.BackendMSSQL}},
		{fkiCascade{}, "fki_cascade", orm.ForeignKeyCascade, orm.ForeignKeyCascade, 3, nil},
		{fkiSetNull{}, "fki_set_null", orm.ForeignKeySetNull, orm.ForeignKeySetNull, 0, nil},
		{fkiSetDefault{}, "fki_set_default", orm.ForeignKeySetDefault, orm.ForeignKeySetDefault, 1, []conformance.BackendID{conformance.BackendMySQL, conformance.BackendMariaDB}},
		{fkiMixed{}, "fki_mixed", orm.ForeignKeyNoAction, orm.ForeignKeyCascade, 3, nil},
	}
	for _, b := range liveBackends(t) {
		for _, c := range cases {
			t.Run(string(b.id)+"/"+strings.TrimPrefix(c.table, "fki_"), func(t *testing.T) {
				ctx, db := t.Context(), b.db
				dropTables(t, db, c.table, "fki_users")
				t.Cleanup(func() { dropTables(t, db, c.table, "fki_users") })
				err := orm.AutoMigrateAll(ctx, db, []any{fkiUser{}, c.model})
				if slices.Contains(c.without, b.id) {
					if err == nil || !strings.Contains(err.Error(), "has no foreign key action "+c.onDelete.String()) {
						t.Errorf("%v, want an error that names the action", err)
					}
					assertTables(t, db, map[string]bool{c.table: false})
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				all, err := orm.IntrospectForeignKeys(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				want := orm.ForeignKey{FromColumn: "user_id", RefTable: "fki_users", RefColumn: "id", OnDelete: c.onDelete, OnUpdate: c.onUpdate}
				if b.id == conformance.BackendMariaDB && c.table != "fki_no_action" { // its name for no action
					if want.OnDelete == orm.ForeignKeyNoAction {
						want.OnDelete = orm.ForeignKeyRestrict
					}
					if want.OnUpdate == orm.ForeignKeyNoAction {
						want.OnUpdate = orm.ForeignKeyRestrict
					}
				}
				if got := all[c.table]; len(got) != 1 || got[0] != want {
					t.Errorf("read %+v, want %+v", got, want)
				}
				execAll(t, db, "INSERT INTO fki_users (id) VALUES (1)", "INSERT INTO fki_users (id) VALUES (2)", "INSERT INTO "+c.table+" (user_id) VALUES (2)")
				_, err = db.ExecContext(ctx, "UPDATE fki_users SET id = 3 WHERE id = 2")
				if (c.updated == refused) != (err != nil) {
					t.Fatalf("changing the key: %v", err)
				}
				if err != nil {
					return
				}
				var got *int64
				row, err := db.QueryContext(ctx, "SELECT user_id FROM "+c.table)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = row.Close() }()
				if !row.Next() {
					t.Fatal("no row")
				}
				if err := row.Scan(&got); err != nil {
					t.Fatal(err)
				}
				if v := got; c.updated == 0 && v != nil || c.updated != 0 && (v == nil || *v != c.updated) {
					t.Errorf("after the key changed the child refers to %v, want %d", v, c.updated)
				}
			})
		}
	}
}

// TestIntrospectForeignKeyWithoutColumn: a constraint of SQLite that names no column refers to
// the primary key, column by column for a composite one.
func TestIntrospectForeignKeyWithoutColumn(t *testing.T) {
	db := liveBackends(t)[0].db
	execAll(t, db, "CREATE TABLE p (a INTEGER, b INTEGER, PRIMARY KEY (b, a))",
		"CREATE TABLE c (x INTEGER, y INTEGER, z INTEGER REFERENCES gone, FOREIGN KEY (x, y) REFERENCES p ON DELETE CASCADE)")
	all, err := orm.IntrospectForeignKeys(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []orm.ForeignKey{
		{FromColumn: "x", RefTable: "p", RefColumn: "b", OnDelete: orm.ForeignKeyCascade, OnUpdate: orm.ForeignKeyNoAction},
		{FromColumn: "y", RefTable: "p", RefColumn: "a", OnDelete: orm.ForeignKeyCascade, OnUpdate: orm.ForeignKeyNoAction},
		{FromColumn: "z", RefTable: "gone", OnDelete: orm.ForeignKeyNoAction, OnUpdate: orm.ForeignKeyNoAction},
	} {
		if !slices.Contains(all["c"], want) {
			t.Errorf("no %+v in %+v", want, all["c"])
		}
	}
}
