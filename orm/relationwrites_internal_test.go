package orm

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

type rwOwner struct {
	ID       int64
	Name     string
	Items    []rwItem
	Refs     []*rwItem `orm:"fk:rw_owner_id"`
	Badge    *rwBadge
	Plate    rwPlate
	Notes    []rwNote `orm:"polymorphic:Owner"`
	Cover    *rwNote  `orm:"polymorphic:Owner"`
	Tags     []rwTag  `orm:"m2m:rw_owner_tags"`
	RwTeamID int64
	RwTeam   *rwTeam
	BossID   *int64
	Boss     rwTeam `orm:"fk:boss_id"`
	DeskID   sql.NullInt64
	Desk     *rwTeam `orm:"fk:desk_id"`
}

type rwItem struct{ ID, RwOwnerID int64 }
type rwBadge struct{ ID, RwOwnerID int64 }
type rwPlate struct{ ID, RwOwnerID int64 }
type rwNote struct {
	ID, OwnerID int64
	OwnerType   string
}
type rwTag struct{ ID int64 }
type rwTeam struct{ ID int64 }

func TestInsertRefusesUnwrittenRelations(t *testing.T) {
	key, zero := int64(7), int64(0)
	for _, tc := range []struct {
		name string
		v    rwOwner
		want []string // in the error; nil when the insert goes ahead
		omit string
	}{
		{"empty", rwOwner{Items: []rwItem{}, Tags: []rwTag{}}, nil, ""},
		{"has-many", rwOwner{Items: []rwItem{{}}}, []string{"rwOwner.Items (has-many)", `Omit("Items")`}, "Items"},
		{"has-many of pointers", rwOwner{Refs: []*rwItem{{ID: 1}}}, []string{"rwOwner.Refs (has-many)"}, "Refs"},
		{"has-one", rwOwner{Badge: &rwBadge{}}, []string{"rwOwner.Badge (has-one)"}, "Badge"},
		{"has-one by value", rwOwner{Plate: rwPlate{ID: 1}}, []string{"rwOwner.Plate (has-one)"}, "Plate"},
		{"polymorphic has-many", rwOwner{Notes: []rwNote{{}}}, []string{"rwOwner.Notes (has-many)"}, "Notes"},
		{"polymorphic has-one", rwOwner{Cover: &rwNote{}}, []string{"rwOwner.Cover (has-one)"}, "Cover"},
		{"many-to-many", rwOwner{Tags: []rwTag{{ID: 1}}}, []string{"rwOwner.Tags (many-to-many)"}, "Tags"},
		{"belongs-to", rwOwner{RwTeam: &rwTeam{ID: 7}}, []string{"rwOwner.RwTeam (belongs-to)", "foreign key RwTeamID is zero", `Omit("RwTeam")`}, "RwTeam"},
		{"belongs-to with its key", rwOwner{RwTeam: &rwTeam{ID: 7}, RwTeamID: 7}, nil, ""},
		{"belongs-to by value", rwOwner{Boss: rwTeam{ID: 7}}, []string{"rwOwner.Boss (belongs-to)"}, "Boss"},
		{"belongs-to, pointer key", rwOwner{Boss: rwTeam{ID: 7}, BossID: &key}, nil, ""},
		{"belongs-to, pointer to zero", rwOwner{Boss: rwTeam{ID: 7}, BossID: &zero}, []string{"foreign key BossID is zero"}, "Boss"},
		{"belongs-to, NULL key", rwOwner{Desk: &rwTeam{ID: 7}}, []string{"foreign key DeskID is zero"}, "Desk"},
		{"belongs-to, nullable key", rwOwner{Desk: &rwTeam{ID: 7}, DeskID: sql.NullInt64{Int64: 7, Valid: true}}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ok := rwOwner{ID: 1}
			for verb, write := range map[string]func(*Repo[rwOwner], *rwOwner) error{
				"Create": func(r *Repo[rwOwner], v *rwOwner) error { return r.Create(ctx, v) },
				"Upsert": func(r *Repo[rwOwner], v *rwOwner) error { return r.Upsert(ctx, v, query.OnConflict("name")) },
				"CreateInBatches: element 1": func(r *Repo[rwOwner], v *rwOwner) error {
					return r.CreateInBatches(ctx, []*rwOwner{&ok, v}, 1)
				},
			} {
				v := tc.v
				sess := &recordSession{d: sqlgen.MySQL}
				err := write(NewRepo[rwOwner](sess), &v)
				if tc.want == nil {
					if err != nil || len(sess.stmts) == 0 {
						t.Errorf("%s: err = %v, statements %q", verb, err, sess.stmts)
					}
					continue
				}
				for _, w := range append(tc.want, "orm: "+verb+": ") {
					if err == nil || !strings.Contains(err.Error(), w) {
						t.Errorf("%s: err = %v, want %q in it", verb, err, w)
					}
				}
				if len(sess.stmts) != 0 {
					t.Errorf("%s ran %q", verb, sess.stmts)
				}
				if err := write(NewRepo[rwOwner](sess).Omit(tc.omit), &v); err != nil {
					t.Errorf("%s with Omit: %v", verb, err)
				}
				if err := write(NewRepo[rwOwner](sess).Select("Name", "RwTeamID"), &v); err != nil {
					t.Errorf("%s with Select: %v", verb, err)
				}
			}
			v := tc.v
			if err := NewRepo[rwOwner](&recordSession{d: sqlgen.MySQL}).Save(ctx, &v); (err != nil) != (tc.want != nil) {
				t.Errorf("Save of a new row: err = %v", err)
			}
			v.ID = 1
			if err := NewRepo[rwOwner](&recordSession{d: sqlgen.MySQL}).Update(ctx, &v); err != nil {
				t.Errorf("Update: %v", err)
			}
			if err := NewRepo[rwOwner](&recordSession{d: sqlgen.MySQL}).Save(ctx, &v); err != nil {
				t.Errorf("Save of an existing row: %v", err)
			}
		})
	}
}

// rwHooked sets relation fields in its hook: the key of one, and rows of another.
type rwHooked struct {
	ID       int64
	Name     string
	RwTeamID int64
	RwTeam   *rwTeam
	Parts    []rwPart
}

type rwPart struct{ ID, RwHookedID int64 }

func (h *rwHooked) BeforeCreate(context.Context, *Event[rwHooked]) error {
	h.Parts = []rwPart{{}}
	return nil
}

func TestInsertChecksRelationsAfterHooks(t *testing.T) {
	sess := &recordSession{d: sqlgen.MySQL}
	err := NewRepo[rwHooked](sess).Create(t.Context(), &rwHooked{})
	if err == nil || !strings.Contains(err.Error(), "rwHooked.Parts (has-many)") || len(sess.stmts) != 0 {
		t.Errorf("Create: err = %v, statements %q", err, sess.stmts)
	}
	err = NewRepo[rwHooked](sess).CreateInBatches(t.Context(), []*rwHooked{{}}, 0)
	if err == nil || !strings.Contains(err.Error(), "element 0: rwHooked.Parts (has-many)") || len(sess.stmts) != 0 {
		t.Errorf("CreateInBatches: err = %v, statements %q", err, sess.stmts)
	}
}

func TestOmitRelationName(t *testing.T) {
	sess := &recordSession{d: sqlgen.MySQL}
	if err := NewRepo[rwOwner](sess).Omit("Items").Update(t.Context(), &rwOwner{ID: 1}); err != nil {
		t.Errorf("Update with a relation omitted: %v", err)
	}
	for name, r := range map[string]*Repo[rwOwner]{
		"Omit of an unknown name":  NewRepo[rwOwner](sess).Omit("Itemz"),
		"Select of a relation":     NewRepo[rwOwner](sess).Select("Items"),
		"Omit of a relation table": NewRepo[rwOwner](sess).Omit("rw_owner_tags"),
	} {
		if err := r.Create(t.Context(), &rwOwner{}); err == nil || !strings.Contains(err.Error(), "has no field or column") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
