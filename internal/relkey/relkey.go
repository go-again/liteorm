package relkey

import (
	"fmt"
	"strconv"
	"strings"

	"liteorm.org/internal/scan"
)

// Kind is the shape of an association that joins on one foreign key.
type Kind uint8

const (
	HasMany   Kind = iota // the foreign key is on the target, one owner to many
	HasOne                // the foreign key is on the target, one owner to one
	BelongsTo             // the foreign key is on the owner
)

// String returns "has-many", "has-one" or "belongs-to".
func (k Kind) String() string {
	switch k {
	case HasMany:
		return "has-many"
	case HasOne:
		return "has-one"
	case BelongsTo:
		return "belongs-to"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Relation is an association field whose keys are wanted.
type Relation struct {
	Owner, Target *Model
	Self          bool        // the owner and the target are one type
	Name          string      // the field's Go name
	Index         []int       // the field's index path in the owner
	Slice         bool        // the field holds many targets
	Gorm          bool        // read the field as GORM does
	Naming        scan.Naming // the strategy that names the keys

	ForeignKey     string // the foreign key the tag names, by column or Go field, "" for none
	References     string // the column it refers to, likewise
	BelongsToFirst bool   // GORM's belongsTo: look for a belongs-to before a has-one
}

// Keys are what joins an association.
type Keys struct {
	Kind       Kind
	ForeignKey Field // on the owner for a belongs-to, else on the target
	Referenced Field // the column it refers to, on the other side
	// ByType: a belongs-to whose foreign key was found by the target's type, not by the
	// field's name. When another belongs-to of the model has the same key, only one of the
	// two can mean it.
	ByType bool
}

// errf is an error about the relation field, which kind describes ("has-many Post").
func (r *Relation) errf(kind, format string, args ...any) error {
	return fmt.Errorf("%s.%s (%s): "+format, append([]any{r.Owner.Type, r.Name, kind}, args...)...)
}

func errAmbiguous(what, a, b string) error {
	return fmt.Errorf("ambiguous %s: both %q and %q exist", what, a, b)
}

// Quoted renders column names for an error: "a" or `"a" or "b"`.
func Quoted(cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = strconv.Quote(c)
	}
	return strings.Join(q, " or ")
}

const setFK = "set `orm:\"fk:<col>\"`"

// Resolve returns the relation's keys. The ones the tag names are never overridden; a key
// that is absent or ambiguous is an error naming what was looked for, never a guess.
//
// A field read as GORM reads it takes GORM's answer when GORM has one (see AsGorm). Any
// other field, and one GORM would refuse, is resolved in this order:
//
//   - the foreign key the tag names, on the owner (belongs-to) or else on the target;
//   - a key on the owner named after the field (Approver -> approver_id): belongs-to;
//   - a key on the owner named after the target's type (person_id): belongs-to, ByType;
//   - a key on the target named after the owner's type: has-one.
//
// A slice is a has-many, whose key can only be on the target.
//
// The error has no prefix: the caller adds it.
func (r *Relation) Resolve() (Keys, error) {
	for _, name := range []string{r.ForeignKey, r.References} {
		if strings.Contains(name, ",") {
			return Keys{}, r.errf(r.Target.Type, "%q names more than one column, and a relation joins on a single one", name)
		}
	}
	if r.Gorm {
		if k, ok, err := r.AsGorm(); ok || err != nil {
			return k, err
		}
	}
	var ownerCands []string
	if !r.Slice {
		kind := BelongsTo.String() + " " + r.Target.Type
		fk, byType, cands, err := r.ownerKey()
		if err != nil {
			return Keys{}, r.errf(kind, "%w on %s — "+setFK, err, r.Owner.Type)
		}
		if fk != nil {
			ref, err := r.Referenced(r.Target, nil, kind)
			return Keys{Kind: BelongsTo, ForeignKey: *fk, Referenced: ref, ByType: byType}, err
		}
		ownerCands = cands
	}

	k := Keys{Kind: HasOne}
	if r.Slice {
		k.Kind = HasMany
	}
	kind := k.Kind.String() + " " + r.Target.Type
	fk, cands, err := r.targetKey()
	switch {
	case err != nil:
		return Keys{}, r.errf(kind, "%w on %s — "+setFK, err, r.Target.Type)
	case fk != nil:
	case r.Slice && r.ForeignKey != "":
		return Keys{}, r.errf(kind, "foreign key %q not found on %s — add the column or "+setFK, r.ForeignKey, r.Target.Type)
	case r.Slice:
		return Keys{}, r.errf(kind, "inferred foreign key %s not found on %s — add the column or "+setFK, Quoted(cands), r.Target.Type)
	case r.ForeignKey != "":
		return Keys{}, r.errf(r.Target.Type, "foreign key %q is a column of neither %s (belongs-to) nor %s (has-one)", r.ForeignKey, r.Owner.Type, r.Target.Type)
	default:
		return Keys{}, r.errf(r.Target.Type, "no foreign key found — for belongs-to add %s on %s, for has-one add %s on %s, or "+setFK,
			Quoted(ownerCands), r.Owner.Type, Quoted(cands), r.Target.Type)
	}
	k.ForeignKey = *fk
	k.Referenced, err = r.Referenced(r.Owner, r.Index, kind)
	return k, err
}

// ownerKey returns the owner's column that is the foreign key of a belongs-to, whether it
// was found by the target's type, and the names it looked for.
func (r *Relation) ownerKey() (fk *Field, byType bool, cands []string, err error) {
	if r.ForeignKey != "" {
		return r.Owner.Lookup(r.Index, r.ForeignKey), false, nil, nil
	}
	cands = Candidates(r.Naming, r.Name, "ID")
	if fk, err = r.Owner.nearest(r.Naming, r.Index, r.Name); fk != nil || err != nil || r.Name == r.Target.Type {
		return fk, false, cands, err
	}
	fk, err = r.Owner.nearest(r.Naming, r.Index, r.Target.Type)
	return fk, true, append(cands, Candidates(r.Naming, r.Target.Type, "ID")...), err
}

// targetKey returns the target's column that is the foreign key of a has-one or has-many,
// and the names it looked for.
func (r *Relation) targetKey() (fk *Field, cands []string, err error) {
	if r.ForeignKey != "" {
		return r.Target.Lookup(nil, r.ForeignKey), nil, nil
	}
	fk, err = r.Target.nearest(r.Naming, nil, r.Owner.Type)
	return fk, Candidates(r.Naming, r.Owner.Type, "ID"), err
}

// Referenced returns the column of m, one side of the relation, that the relation refers
// to: the one the tag names, else m's primary key, which must be a single column. beside
// is the relation field's index path when m holds it.
func (r *Relation) Referenced(m *Model, beside []int, kind string) (Field, error) {
	return r.reference(m, beside, r.References, kind)
}

func (r *Relation) reference(m *Model, beside []int, name, kind string) (Field, error) {
	if name != "" {
		if f := m.Lookup(beside, name); f != nil {
			return *f, nil
		}
		return Field{}, r.errf(kind, "the referenced column %q is not a column of %s", name, m.Type)
	}
	switch pks := m.PKs(); len(pks) {
	case 0:
		return Field{}, r.errf(kind, "type %s has no primary key", m.Label)
	case 1:
		return pks[0], nil
	}
	return Field{}, r.errf(kind, "type %s has a composite primary key; a single-column one is required", m.Label)
}

// Join are the keys of a many-to-many relation.
type Join struct {
	Owner, Target     Field  // the columns the join table refers to
	OwnerFK, TargetFK string // the join table's columns that refer to them
}

// ResolveJoin returns the keys of a many-to-many through the join table table. Each side
// is joined on its primary key, or on the column ForeignKey (the owner's) or References
// (the target's) names. ownerFK and targetFK are the join table's columns the tag names,
// "" for none.
//
// The join table has no model whose columns could be checked, so the names of the others
// follow the relation field: GORM's when the field is read as GORM reads it, else native.
// They are named after the two types. When that gives both the same name, as in a relation
// of a type with itself, the target's is named after the field (Friends -> friend_id). Two
// equal names are an error, wherever they come from.
//
// The error has no prefix: the caller adds it.
func (r *Relation) ResolveJoin(table, ownerFK, targetFK string) (Join, error) {
	kind := "many-to-many " + r.Target.Type
	for _, name := range []string{r.ForeignKey, r.References, ownerFK, targetFK} {
		if strings.Contains(name, ",") {
			return Join{}, r.errf(kind, "%q names more than one column, and a relation joins on a single one", name)
		}
	}
	var j Join
	var err error
	if j.Owner, err = r.reference(r.Owner, r.Index, r.ForeignKey, kind); err != nil {
		return Join{}, err
	}
	if j.Target, err = r.reference(r.Target, nil, r.References, kind); err != nil {
		return Join{}, err
	}
	name := func(typ string, key Field) string {
		if r.Gorm {
			return scan.GormNaming.Column(UpperFirst(typ) + key.GoName)
		}
		return Candidates(r.Naming, typ, "ID")[0]
	}
	if j.OwnerFK = ownerFK; ownerFK == "" {
		j.OwnerFK = name(r.Owner.Type, j.Owner)
	}
	if j.TargetFK = targetFK; targetFK == "" {
		j.TargetFK = name(r.Target.Type, j.Target)
		if strings.EqualFold(j.TargetFK, j.OwnerFK) {
			if r.Gorm && r.Name == r.Target.Type {
				j.TargetFK = scan.GormNaming.Column(UpperFirst(r.Target.Type) + j.Target.GoName + "Reference")
			} else {
				j.TargetFK = name(scan.Singular(r.Name), j.Target)
			}
		}
	}
	if strings.EqualFold(j.TargetFK, j.OwnerFK) {
		return Join{}, r.errf(kind, "both keys of the join table %q are named %q — name them apart with `orm:\"joinfk:<col>\"` (the owner's) and `orm:\"joinref:<col>\"`", table, j.OwnerFK)
	}
	return j, nil
}

// GormJoinColumn returns the join table column GORM makes of a joinForeignKey or
// joinReferences value, which it reads as the name of a Go field.
func GormJoinColumn(value string) string { return scan.GormNaming.Column(UpperFirst(value)) }

// UpperFirst returns s with its first letter, when it is an ASCII one, in upper case.
func UpperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
