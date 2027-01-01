package random_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models of the random programs with relations. Each has the columns name, rank and qty,
// so that a query on two of them has to say which one it means.

// Org has a key that the database assigns, a soft delete and a relation to its own table.
type Org struct {
	ID        int64         `orm:"id,pk"`
	Name      string        `orm:"name,notnull,size:40"`
	Rank      sql.NullInt64 `orm:"rank"`
	Qty       int64         `orm:"qty,notnull"`
	Slug      string        `orm:"slug,notnull,size:40"`
	ParentID  *int64        `orm:"parent_id"`
	DeletedAt *time.Time    `orm:"deleted_at,softdelete"`

	Parent   *Org     `orm:"fk:parent_id"`
	Children []*Org   `orm:"fk:parent_id"`
	Staff    []Person `orm:"fk:org_id"`
	Desk     *Desk    `orm:"fk:org_id"`
	Notes    []Note   `orm:"polymorphic:Owner"`
	Sites    []*Site  `orm:"fk:org_slug,references:slug"`
	Partners []*Org   `orm:"m2m:rel_partners,joinfk:org_id,joinref:partner_id"`
	Wards    []*Ward  `orm:"fk:org_id"`
}

func (Org) TableName() string { return "rel_orgs" }

// Person has a text for its key.
type Person struct {
	Code      string         `orm:"code,pk,size:40"`
	Name      string         `orm:"name,notnull,size:40"`
	Rank      *int64         `orm:"rank"`
	Qty       int64          `orm:"qty,notnull"`
	OrgID     *int64         `orm:"org_id"`
	BossCode  sql.NullString `orm:"boss_code,size:40"`
	DeletedAt sql.NullTime   `orm:"deleted_at,softdelete"`

	Org     *Org      `orm:"fk:org_id"`
	Boss    *Person   `orm:"fk:boss_code"`
	Reports []Person  `orm:"fk:boss_code"`
	Seat    Desk      `orm:"fk:person_code"`
	Skills  []*Skill  `orm:"m2m:rel_person_skills,joinfk:person_code,joinref:skill_id"`
	Friends []*Person `orm:"m2m:rel_friends,joinfk:person_code,joinref:friend_code"`

	Seen int `orm:"-"` // how often its AfterFind hook ran
}

func (Person) TableName() string { return "rel_people" }

func (p *Person) AfterFind(context.Context, *orm.Event[Person]) error { p.Seen++; return nil }

// Desk has a key of 32 bits and plain foreign keys, one of a column that takes no NULL.
type Desk struct {
	ID         uint32        `orm:"id,pk"`
	Name       string        `orm:"name,notnull,size:40"`
	Rank       sql.NullInt64 `orm:"rank"`
	Qty        int64         `orm:"qty,notnull"`
	OrgID      int64         `orm:"org_id"`
	PersonCode string        `orm:"person_code,notnull,size:40"`

	Org    Org     `orm:"fk:org_id"`
	Person *Person `orm:"fk:person_code"`
	Notes  []*Note `orm:"polymorphic:Owner"`
	Main   *Note   `orm:"polymorphic:Owner,polymorphicvalue:main"`
}

func (Desk) TableName() string { return "rel_desks" }

// Note belongs to an Org or a Desk, which has one that is its main note.
type Note struct {
	ID        int64         `orm:"id,pk"`
	Name      string        `orm:"name,notnull,size:40"`
	Rank      sql.NullInt64 `orm:"rank"`
	Qty       int64         `orm:"qty,notnull"`
	OwnerID   sql.NullInt64 `orm:"owner_id"`
	OwnerType string        `orm:"owner_type,notnull,size:40"`
	DeletedAt *time.Time    `orm:"deleted_at,softdelete"`

	Sites []Site `orm:"m2m:rel_site_notes,joinfk:note_id,joinref:site_id"`
}

func (Note) TableName() string { return "rel_notes" }

// GrantKey is a key that is stored as JSON.
type GrantKey struct {
	A string `json:"a"`
	B int    `json:"b"`
}

// Site refers to an Org by a column that is not its key, and to a Grant by one with a codec.
type Site struct {
	ID       int64     `orm:"id,pk"`
	Name     string    `orm:"name,notnull,size:40"`
	Rank     *int64    `orm:"rank"`
	Qty      int64     `orm:"qty,notnull"`
	OrgSlug  *string   `orm:"org_slug,size:40"`
	GrantKey *GrantKey `orm:"grant_key,size:80,codec:json"`
	WardSlug string    `orm:"ward_slug,notnull,size:40"`

	Org   *Org   `orm:"fk:org_slug,references:slug"`
	Ward  *Ward  `orm:"fk:ward_slug,references:slug"`
	Grant *Grant `orm:"fk:grant_key"`
	Notes []Note `orm:"m2m:rel_site_notes,joinfk:site_id,joinref:note_id"`
}

func (Site) TableName() string { return "rel_sites" }

// Grant has a key with a codec.
type Grant struct {
	Key  GrantKey      `orm:"key,pk,size:80,codec:json"`
	Name string        `orm:"name,notnull,size:40"`
	Rank sql.NullInt64 `orm:"rank"`
	Qty  int64         `orm:"qty,notnull"`

	Sites  []Site  `orm:"fk:grant_key"`
	Skills []Skill `orm:"m2m:rel_grant_skills,joinfk:grant_key,joinref:skill_id"`
}

func (Grant) TableName() string { return "rel_grants" }

// Ward has a key of two columns, of which the first refers to an Org and the other isn't next to
// it. Its relations to other models go by a column that is no part of the key.
type Ward struct {
	OrgID     int64         `orm:"org_id,pk"`
	Name      string        `orm:"name,notnull,size:40"`
	Rank      sql.NullInt64 `orm:"rank"`
	Qty       int64         `orm:"qty,notnull"`
	Room      uuid.UUID     `orm:"room,pk"`
	Slug      string        `orm:"slug,notnull,size:40"`
	DeletedAt *time.Time    `orm:"deleted_at,softdelete"`

	Org    *Org     `orm:"fk:org_id"`
	Sites  []Site   `orm:"fk:ward_slug,references:slug"`
	Skills []*Skill `orm:"m2m:rel_ward_skills,fk:slug,joinfk:ward_slug,joinref:skill_id"`
}

func (Ward) TableName() string { return "rel_wards" }

// Skill has a UUID for its key and is reached through join tables only.
type Skill struct {
	ID        uuid.UUID     `orm:"id,pk"`
	Name      string        `orm:"name,notnull,size:40"`
	Rank      sql.NullInt64 `orm:"rank"`
	Qty       int64         `orm:"qty,notnull"`
	DeletedAt *time.Time    `orm:"deleted_at,softdelete"`

	People []Person `orm:"m2m:rel_person_skills,joinfk:skill_id,joinref:person_code"`
	Grants []*Grant `orm:"m2m:rel_grant_skills,joinfk:skill_id,joinref:grant_key"`
	Wards  []Ward   `orm:"m2m:rel_ward_skills,joinfk:skill_id,joinref:ward_slug,references:slug"`
}

func (Skill) TableName() string { return "rel_skills" }

// Friend is the model of a join table with columns of its own.
type Friend struct {
	PersonCode string        `orm:"person_code,pk,size:40"`
	FriendCode string        `orm:"friend_code,pk,size:40"`
	Rank       sql.NullInt64 `orm:"rank"`
}

func (Friend) TableName() string { return "rel_friends" }

// The rows of the join tables that AutoMigrate makes.
type (
	partnerLink struct {
		OrgID     int64 `orm:"org_id,pk"`
		PartnerID int64 `orm:"partner_id,pk"`
	}
	skillLink struct {
		PersonCode string    `orm:"person_code,pk"`
		SkillID    uuid.UUID `orm:"skill_id,pk"`
	}
	siteNoteLink struct {
		SiteID int64 `orm:"site_id,pk"`
		NoteID int64 `orm:"note_id,pk"`
	}
	grantLink struct {
		GrantKey GrantKey  `orm:"grant_key,pk,codec:json"`
		SkillID  uuid.UUID `orm:"skill_id,pk"`
	}
	wardLink struct {
		WardSlug string    `orm:"ward_slug,pk"`
		SkillID  uuid.UUID `orm:"skill_id,pk"`
	}
	// deskRow is a Desk that tells a foreign key that is NULL from one that is zero.
	deskRow struct {
		ID         uint32        `orm:"id,pk"`
		Name       string        `orm:"name,notnull"`
		Rank       sql.NullInt64 `orm:"rank"`
		Qty        int64         `orm:"qty,notnull"`
		OrgID      sql.NullInt64 `orm:"org_id"`
		PersonCode string        `orm:"person_code,notnull"`
	}
)

func (partnerLink) TableName() string  { return "rel_partners" }
func (skillLink) TableName() string    { return "rel_person_skills" }
func (siteNoteLink) TableName() string { return "rel_site_notes" }
func (grantLink) TableName() string    { return "rel_grant_skills" }
func (wardLink) TableName() string     { return "rel_ward_skills" }
func (deskRow) TableName() string      { return "rel_desks" }

// relModel is a model with its relations and the calls that need its type.
type relModel struct {
	*schema
	relCalls
	rels []*relation
}

// relation is a relation field, described by hand and not by what LiteORM finds.
type relation struct {
	owner, target       *relModel
	field               string
	index               []int
	kind                orm.RelKind
	ownerCol, targetCol int // the columns that are equal, of the owner and of the target
	link                *schema
	linkOwner           int // the columns of link
	linkTarget          int
	poly                int // the target's column with the type of the owner, or -1
	polyVal             string
	relCallsOf
}

func (r *relation) many() bool { return r.kind == orm.RelHasMany || r.kind == orm.RelManyToMany }

// byKey tells whether the target has one row at most for a value of the relation's column.
func (r *relation) byKey() bool { return slices.Equal(r.target.keys, []int{r.targetCol}) }

func (r *relation) String() string { return r.owner.typ.Name() + "." + r.field }

var (
	relModels []*relModel
	relLinks  []*relTable // the join tables
	relByType = map[reflect.Type]*relModel{}
)

// relTable is a table and how to read it.
type relTable struct {
	*schema
	dump func(ctx context.Context, sess liteorm.Session) ([]row, error)
}

// col is the index of the column of that name.
func (s *schema) col(name string) int {
	i := slices.IndexFunc(s.cols, func(c column) bool { return c.name == name })
	if i < 0 {
		panic(s.table + " has no column " + name)
	}
	return i
}

func dumpOf[T any]() *relTable {
	s := schemaOf(reflect.TypeFor[T]())
	return &relTable{s, func(ctx context.Context, sess liteorm.Session) ([]row, error) {
		got, err := query.Select[T](sess).All(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]row, len(got))
		for i := range got {
			out[i] = s.load(reflect.ValueOf(&got[i]).Elem())
		}
		return out, nil
	}}
}

func addModel[T any](dump *relTable) {
	m := &relModel{schema: schemaOf(reflect.TypeFor[T]())}
	m.relCalls = relRepo[T]{m, dump}
	relModels = append(relModels, m)
	relByType[m.typ] = m
}

func addRel[P, C any](field string, kind orm.RelKind, ownerCol, targetCol string) *relation {
	p, c := relByType[reflect.TypeFor[P]()], relByType[reflect.TypeFor[C]()]
	f, ok := p.typ.FieldByName(field)
	if !ok {
		panic(fmt.Sprintf("%s has no field %s", p.typ, field))
	}
	r := &relation{owner: p, target: c, field: field, index: f.Index, kind: kind, ownerCol: p.col(ownerCol), targetCol: c.col(targetCol), poly: -1, relCallsOf: relPair[P, C]{field}}
	p.rels = append(p.rels, r)
	return r
}

func (r *relation) through(link *relTable, owner, target string) {
	r.link, r.linkOwner, r.linkTarget = link.schema, link.col(owner), link.col(target)
}

func (r *relation) typed(col, val string) { r.poly, r.polyVal = r.target.col(col), val }

func init() {
	addModel[Org](dumpOf[Org]())
	addModel[Person](dumpOf[Person]())
	addModel[Desk](dumpOf[deskRow]())
	addModel[Note](dumpOf[Note]())
	addModel[Grant](dumpOf[Grant]())
	addModel[Site](dumpOf[Site]())
	addModel[Skill](dumpOf[Skill]())
	addModel[Ward](dumpOf[Ward]())
	partners, friends, skills := dumpOf[partnerLink](), dumpOf[Friend](), dumpOf[skillLink]()
	siteNotes, grantSkills, wardSkills := dumpOf[siteNoteLink](), dumpOf[grantLink](), dumpOf[wardLink]()
	relLinks = []*relTable{partners, friends, skills, siteNotes, grantSkills, wardSkills}

	addRel[Org, Org]("Parent", orm.RelBelongsTo, "parent_id", "id")
	addRel[Org, Org]("Children", orm.RelHasMany, "id", "parent_id")
	addRel[Org, Person]("Staff", orm.RelHasMany, "id", "org_id")
	addRel[Org, Desk]("Desk", orm.RelHasOne, "id", "org_id")
	addRel[Org, Note]("Notes", orm.RelHasMany, "id", "owner_id").typed("owner_type", "rel_orgs")
	addRel[Org, Site]("Sites", orm.RelHasMany, "slug", "org_slug")
	addRel[Org, Org]("Partners", orm.RelManyToMany, "id", "id").through(partners, "org_id", "partner_id")
	addRel[Person, Org]("Org", orm.RelBelongsTo, "org_id", "id")
	addRel[Person, Person]("Boss", orm.RelBelongsTo, "boss_code", "code")
	addRel[Person, Person]("Reports", orm.RelHasMany, "code", "boss_code")
	addRel[Person, Desk]("Seat", orm.RelHasOne, "code", "person_code")
	addRel[Person, Skill]("Skills", orm.RelManyToMany, "code", "id").through(skills, "person_code", "skill_id")
	addRel[Person, Person]("Friends", orm.RelManyToMany, "code", "code").through(friends, "person_code", "friend_code")
	addRel[Desk, Org]("Org", orm.RelBelongsTo, "org_id", "id")
	addRel[Desk, Person]("Person", orm.RelBelongsTo, "person_code", "code")
	addRel[Desk, Note]("Notes", orm.RelHasMany, "id", "owner_id").typed("owner_type", "rel_desks")
	addRel[Desk, Note]("Main", orm.RelHasOne, "id", "owner_id").typed("owner_type", "main")
	addRel[Note, Site]("Sites", orm.RelManyToMany, "id", "id").through(siteNotes, "note_id", "site_id")
	addRel[Site, Org]("Org", orm.RelBelongsTo, "org_slug", "slug")
	addRel[Site, Grant]("Grant", orm.RelBelongsTo, "grant_key", "key")
	addRel[Site, Note]("Notes", orm.RelManyToMany, "id", "id").through(siteNotes, "site_id", "note_id")
	addRel[Grant, Site]("Sites", orm.RelHasMany, "key", "grant_key")
	addRel[Grant, Skill]("Skills", orm.RelManyToMany, "key", "id").through(grantSkills, "grant_key", "skill_id")
	addRel[Skill, Person]("People", orm.RelManyToMany, "id", "code").through(skills, "skill_id", "person_code")
	addRel[Org, Ward]("Wards", orm.RelHasMany, "id", "org_id")
	addRel[Ward, Org]("Org", orm.RelBelongsTo, "org_id", "id")
	addRel[Ward, Site]("Sites", orm.RelHasMany, "slug", "ward_slug")
	addRel[Site, Ward]("Ward", orm.RelBelongsTo, "ward_slug", "slug")
	addRel[Ward, Skill]("Skills", orm.RelManyToMany, "slug", "id").through(wardSkills, "ward_slug", "skill_id")
	addRel[Skill, Ward]("Wards", orm.RelManyToMany, "id", "slug").through(wardSkills, "skill_id", "ward_slug")
	addRel[Skill, Grant]("Grants", orm.RelManyToMany, "id", "key").through(grantSkills, "skill_id", "grant_key")
}

// relCalls are the calls on a model. A row is passed as a pointer to its struct.
type relCalls interface {
	dump(ctx context.Context, sess liteorm.Session) ([]row, error)
	create(ctx context.Context, sess liteorm.Session, v any) error
	createWithRelations(ctx context.Context, sess liteorm.Session, v any) error
	update(ctx context.Context, sess liteorm.Session, v any) error
	del(ctx context.Context, sess liteorm.Session, v any) error
	forceDelete(ctx context.Context, sess liteorm.Session, v any) error
	restore(ctx context.Context, sess liteorm.Session, v any) error
	// preload loads paths on the structs of a slice, all at once or each on its own.
	preload(ctx context.Context, sess liteorm.Session, parents reflect.Value, paths []loadPath, one bool) error
	loadPath(ctx context.Context, sess liteorm.Session, parents reflect.Value, p loadPath) error
	find(ctx context.Context, sess liteorm.Session, v *relView) (reflect.Value, error)
	selection(sess liteorm.Session) joinBuilder
	fromSub(sess liteorm.Session, alias string, sub query.Subquery) joinBuilder
	fromCTE(sess liteorm.Session, name string, sub query.Subquery) joinBuilder
	deleteMatching(ctx context.Context, sess liteorm.Session, ps []query.Predicate) (int64, error)
	updateWhere(ctx context.Context, sess liteorm.Session, set []query.Assignment, from string, on string, ps []query.Predicate) (int64, error)
	updateReturning(ctx context.Context, sess liteorm.Session, set []query.Assignment, from string, on string, ps []query.Predicate) ([]row, error)
	deleteWhere(ctx context.Context, sess liteorm.Session, ps []query.Predicate) (int64, error)
}

type relRepo[T any] struct {
	m    *relModel
	rows *relTable
}

func (c relRepo[T]) dump(ctx context.Context, sess liteorm.Session) ([]row, error) {
	return c.rows.dump(ctx, sess)
}

func (relRepo[T]) create(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).Create(ctx, v.(*T))
}

func (relRepo[T]) createWithRelations(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).CreateWithRelations(ctx, v.(*T))
}

func (relRepo[T]) update(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).Update(ctx, v.(*T))
}

func updating[T any](sess liteorm.Session, set []query.Assignment, from, on string, ps []query.Predicate) *query.UpdateBuilder[T] {
	u := query.Update[T](sess).Set(set...)
	if from != "" {
		u.From(from).Where(on)
	}
	return u.Filter(ps...)
}

func (relRepo[T]) updateWhere(ctx context.Context, sess liteorm.Session, set []query.Assignment, from, on string, ps []query.Predicate) (int64, error) {
	return updating[T](sess, set, from, on, ps).Exec(ctx)
}

func (c relRepo[T]) updateReturning(ctx context.Context, sess liteorm.Session, set []query.Assignment, from, on string, ps []query.Predicate) ([]row, error) {
	vs, err := updating[T](sess, set, from, on, ps).Returning(ctx)
	out := make([]row, len(vs))
	for i := range vs {
		out[i] = c.m.load(reflect.ValueOf(&vs[i]).Elem())
	}
	return out, err
}

func (relRepo[T]) deleteMatching(ctx context.Context, sess liteorm.Session, ps []query.Predicate) (int64, error) {
	return orm.NewRepo[T](sess).Filter(ps...).DeleteMatching(ctx)
}

func (relRepo[T]) deleteWhere(ctx context.Context, sess liteorm.Session, ps []query.Predicate) (int64, error) {
	return query.Delete[T](sess).Filter(ps...).Exec(ctx)
}

func (relRepo[T]) del(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).Delete(ctx, v.(*T))
}

func (relRepo[T]) forceDelete(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).ForceDelete(ctx, v.(*T))
}

func (relRepo[T]) restore(ctx context.Context, sess liteorm.Session, v any) error {
	return orm.NewRepo[T](sess).Restore(ctx, v.(*T))
}

func (relRepo[T]) preload(ctx context.Context, sess liteorm.Session, parents reflect.Value, paths []loadPath, one bool) error {
	pre := orm.NewPreloader[T](sess)
	for _, p := range paths {
		pre.With(p.path(), p.options()...)
	}
	list := parents.Interface().([]T)
	if !one {
		return pre.Load(ctx, list)
	}
	for i := range list {
		if err := pre.LoadOne(ctx, &list[i]); err != nil {
			return err
		}
	}
	return nil
}

func (relRepo[T]) loadPath(ctx context.Context, sess liteorm.Session, parents reflect.Value, p loadPath) error {
	return orm.LoadPath(ctx, sess, parents.Interface().([]T), p.path(), p.options()...)
}

// relCallsOf are the calls on a relation.
type relCallsOf interface {
	loadField(ctx context.Context, sess liteorm.Session, parents reflect.Value, opts []orm.LoadOption) error
	assoc(sess liteorm.Session, owner any) (relHandle, error)
	attach(ctx context.Context, sess liteorm.Session, owner any, targets []reflect.Value) error
	detach(ctx context.Context, sess liteorm.Session, owner any, targets []reflect.Value) error
}

// relHandle is an orm.Association without its types. The targets are pointers to structs.
type relHandle struct {
	attach, detach, replace func(ctx context.Context, targets []reflect.Value) error
	clear                   func(ctx context.Context) error
	count                   func(ctx context.Context) (int64, error)
}

type relPair[P, C any] struct{ field string }

func pointersTo[C any](targets []reflect.Value) []*C {
	out := make([]*C, len(targets))
	for i, t := range targets {
		out[i] = t.Interface().(*C)
	}
	return out
}

func (r relPair[P, C]) loadField(ctx context.Context, sess liteorm.Session, parents reflect.Value, opts []orm.LoadOption) error {
	return orm.Load[P, C](ctx, sess, parents.Interface().([]P), r.field, opts...)
}

func (r relPair[P, C]) assoc(sess liteorm.Session, owner any) (relHandle, error) {
	a, err := orm.AssociationOf[P, C](sess, owner.(*P), r.field)
	if err != nil {
		return relHandle{}, err
	}
	return relHandle{
		attach:  func(ctx context.Context, ts []reflect.Value) error { return a.Attach(ctx, pointersTo[C](ts)...) },
		detach:  func(ctx context.Context, ts []reflect.Value) error { return a.Detach(ctx, pointersTo[C](ts)...) },
		replace: func(ctx context.Context, ts []reflect.Value) error { return a.Replace(ctx, pointersTo[C](ts)...) },
		clear:   a.Clear, count: a.Count,
	}, nil
}

func (r relPair[P, C]) attach(ctx context.Context, sess liteorm.Session, owner any, targets []reflect.Value) error {
	return orm.Attach(ctx, sess, owner.(*P), r.field, pointersTo[C](targets)...)
}

func (r relPair[P, C]) detach(ctx context.Context, sess liteorm.Session, owner any, targets []reflect.Value) error {
	return orm.Detach(ctx, sess, owner.(*P), r.field, pointersTo[C](targets)...)
}
