package orm

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"liteorm.org/internal/relkey"
	"liteorm.org/internal/scan"
)

// columnsOnly returns a schema of t's columns, without relations: resolving a target type
// through it never recurses back into relation building.
func columnsOnly(t reflect.Type) *Schema {
	s := &Schema{Type: t, Relations: map[string]*Relation{}}
	// A misshaped tag surfaces when t's own schema resolves; here it only truncates the
	// column list.
	_ = walkColumns(t, nil, "", s)
	return s
}

// modelCache holds what the inference of relation keys needs to know about a type.
var modelCache scan.GenCache[reflect.Type, *relkey.Model]

// modelOf describes the columns of t for the inference of relation keys.
func modelOf(t reflect.Type) *relkey.Model {
	return modelCache.Get(t, func() *relkey.Model {
		m := &relkey.Model{Type: t.Name(), Label: t.String()}
		for _, f := range columnsOnly(t).Fields {
			m.Fields = append(m.Fields, relkey.Field{GoName: f.GoName, Column: f.Column, Index: f.GoIndex, PK: f.PrimaryKey})
		}
		addEmbeds(m, t, nil, "")
		return m
	})
}

// addEmbeds adds the structs embedded in t, which is at the index path prefix in m, whose
// columns have the prefix colPrefix there.
func addEmbeds(m *relkey.Model, t reflect.Type, prefix []int, colPrefix string) {
	for i := range t.NumField() {
		sf := t.Field(i)
		if !scan.Flattened(sf) {
			continue
		}
		p, embedded := scan.EmbeddedInfo(sf)
		if !embedded {
			continue
		}
		et := sf.Type
		for et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		e := relkey.Embed{Index: append(slices.Clone(prefix), i), Type: et.Name(), Prefix: colPrefix + p}
		for _, pk := range modelOf(et).PKs() {
			e.PKs = append(e.PKs, append(slices.Clone(e.Index), pk.Index...))
		}
		m.Embeds = append(m.Embeds, e)
		addEmbeds(m, et, e.Index, e.Prefix)
	}
}

// inferRelation resolves an association field into a Relation. The keys its tag names are
// taken as they are; the others are found by the rules of [relkey.Relation.Resolve] and
// ResolveJoin, where a key that is absent or ambiguous is an error, never a silent guess.
func inferRelation(owner reflect.Type, sf reflect.StructField, idx []int, s *Schema) (*Relation, error) {
	target, slice := pointee(sf.Type), false
	if target.Kind() == reflect.Slice {
		target, slice = pointee(target.Elem()), true
	}
	if target.Kind() != reflect.Struct {
		return nil, fmt.Errorf("orm: %s.%s: a relation field holds a model or a slice of them, or a pointer to either, not a %s", owner.Name(), sf.Name, sf.Type)
	}
	opts := relationOptions(sf)
	kind, _ := scan.LookupTag(sf)
	_, gormTag := scan.TagGorm.Lookup(sf)
	naming := scan.ActiveNaming()
	r := &relkey.Relation{
		Owner: modelOf(owner), Target: modelOf(target), Self: owner == target,
		Name: sf.Name, Index: idx, Slice: slice,
		Gorm: gormTag || naming == scan.GormNaming, Naming: naming,
		ForeignKey: opts[scan.OptFK], References: opts[scan.OptReferences],
		BelongsToFirst: opts[scan.OptBelongsTo] != "",
	}
	if poly, ok := polymorphicSpec(opts); ok {
		if kind == scan.TagGorm { // GORM names the owner's column in foreignKey: here
			r.References = r.ForeignKey
		}
		rel, err := inferPolymorphic(r, target, s.Table, poly)
		if err != nil {
			return nil, err
		}
		if err := rel.readConstraint(kind, opts); err != nil {
			return nil, fmt.Errorf("orm: %s.%s: %w", owner.Name(), sf.Name, err)
		}
		if rel.Constraint {
			return nil, fmt.Errorf("orm: %s.%s: a polymorphic relation can't have a foreign key constraint, because %s.%s refers to the rows of several tables", owner.Name(), sf.Name, r.Target.Type, rel.TargetKey)
		}
		return rel, nil
	}
	if table, ok := opts[scan.OptM2M]; ok && r.Slice {
		joinFK, joinRef := opts[scan.OptJoinFK], opts[scan.OptJoinRef]
		if kind == scan.TagGorm {
			table = scan.GormJoinTable(table)
			joinFK, joinRef = relkey.GormJoinColumn(joinFK), relkey.GormJoinColumn(joinRef)
		}
		j, err := r.ResolveJoin(table, joinFK, joinRef)
		if err != nil {
			return nil, fmt.Errorf("orm: %w", err)
		}
		rel := &Relation{
			GoName: sf.Name, Kind: RelManyToMany, Target: target, GoIndex: idx,
			OwnerKey: j.Owner.Column, TargetKey: j.Target.Column,
			JoinTable: table, OwnerFK: j.OwnerFK, TargetFK: j.TargetFK,
		}
		if err := rel.readConstraint(kind, opts); err != nil {
			return nil, fmt.Errorf("orm: %s.%s: %w", owner.Name(), sf.Name, err)
		}
		return rel, nil
	}
	k, err := r.Resolve()
	if err != nil {
		if _, ok := reflect.PointerTo(target).MethodByName("GormValue"); ok {
			return nil, fmt.Errorf("orm: %w; %s has a GormValue method, which LiteORM doesn't call: for a column that holds a value of the type, give it the methods Value and Scan, or the field a codec", err, r.Target.Type)
		}
		return nil, fmt.Errorf("orm: %w", err)
	}
	rel := &Relation{GoName: sf.Name, Kind: RelHasMany, Target: target, OwnerKey: k.Referenced.Column, TargetKey: k.ForeignKey.Column, GoIndex: idx, byType: k.ByType}
	switch k.Kind {
	case relkey.HasOne:
		rel.Kind = RelHasOne
	case relkey.BelongsTo:
		rel.Kind, rel.OwnerKey, rel.TargetKey = RelBelongsTo, k.ForeignKey.Column, k.Referenced.Column
	}
	if err := rel.readConstraint(kind, opts); err != nil {
		return nil, fmt.Errorf("orm: %s.%s: %w", owner.Name(), sf.Name, err)
	}
	return rel, nil
}

// pointee returns the type that t, a pointer of any depth, points to, or t itself.
func pointee(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// checkSharedKeys returns an error when a belongs-to found its foreign key by its
// target's type alone and another belongs-to of the model uses the same key: at most one
// of the two can mean it, so the first has to name its own.
func checkSharedKeys(s *Schema) error {
	for _, rel := range s.relations {
		if !rel.byType {
			continue
		}
		for _, other := range s.relations {
			if other == rel || other.Kind != RelBelongsTo || other.OwnerKey != rel.OwnerKey {
				continue
			}
			return fmt.Errorf("orm: %s.%s (belongs-to %s): no foreign key %s found, and %q, named after the type, is the key of %s.%s — add the column or set `orm:\"fk:<col>\"`",
				s.Type.Name(), rel.GoName, rel.Target.Name(), relkey.Quoted(relkey.Candidates(scan.ActiveNaming(), rel.GoName, "ID")), rel.OwnerKey, s.Type.Name(), other.GoName)
		}
	}
	return nil
}

// checkKeyCodecs returns an error when the relation rel of s refers to a primary key with a
// codec through a foreign key without that codec, which would hold another value than the
// key does. The join table of a many-to-many relation stores both keys as their columns do.
func checkKeyCodecs(s *Schema, rel *Relation) error {
	if rel.Kind == RelManyToMany {
		return nil
	}
	target := columnsOnly(rel.Target)
	refModel, ref := s, s.fieldByColumn(rel.OwnerKey)
	fkModel, fk := target, target.fieldByColumn(rel.TargetKey)
	if rel.Kind == RelBelongsTo {
		refModel, ref, fkModel, fk = fkModel, fk, refModel, ref
	}
	if ref == nil || fk == nil || !ref.PrimaryKey || ref.Codec == fk.Codec || ref.Codec == "" {
		return nil
	}
	return fmt.Errorf("orm: %s.%s (%s %s): the key %s.%s is stored through codec %q, so its foreign key %s.%s needs codec:%s too",
		s.Type.Name(), rel.GoName, rel.Kind, rel.Target.Name(), refModel.Type.Name(), ref.GoName, ref.Codec, fkModel.Type.Name(), fk.GoName, ref.Codec)
}

// inferPolymorphic builds a polymorphic has-many (slice) or has-one (non-slice)
// relation: the target carries <name>_id + <name>_type columns, and loads/writes
// constrain the type column to a constant (the owner's table name by default) so
// one table can be owned by several owner types — gorm's `polymorphic:Owner`. The
// id/type columns are overridable (polymorphicid / polymorphictype) and the
// constant via polymorphicvalue. A missing column on the target is a hard error
// naming both. The inverse direction (target.Owner resolving back to one of
// several owner types) is out of scope — see the associations guide.
func inferPolymorphic(r *relkey.Relation, target reflect.Type, ownerTable string, spec polymorphic) (*Relation, error) {
	in := fmt.Sprintf("%s.%s (polymorphic %s)", r.Owner.Type, r.Name, r.Target.Type)
	column := func(override, suffix, what, option string) (string, []string, error) {
		cands := relkey.Candidates(r.Naming, spec.name, suffix)
		var f *relkey.Field
		var err error
		if override != "" {
			f, cands = r.Target.Lookup(nil, override), []string{override}
		} else if f, err = r.Target.Pick(cands, what); err != nil {
			return "", nil, fmt.Errorf("orm: %s: %w on %s — set %s", in, err, r.Target.Type, option)
		}
		if f == nil {
			return "", cands, nil
		}
		return f.Column, cands, nil
	}
	idCol, idCands, err := column(spec.idCol, "ID", "polymorphic id column", "polymorphicid")
	if err != nil {
		return nil, err
	}
	typeCol, typeCands, err := column(spec.typeCol, "Type", "polymorphic type column", "polymorphictype")
	if err != nil {
		return nil, err
	}
	var missing, fix []string
	if idCol == "" {
		missing = append(missing, "an id column "+relkey.Quoted(idCands))
		fix = append(fix, "polymorphicid")
	}
	if typeCol == "" {
		missing = append(missing, "a type column "+relkey.Quoted(typeCands))
		fix = append(fix, "polymorphictype")
	}
	if len(missing) > 0 {
		pronoun := "it"
		if len(missing) > 1 {
			pronoun = "them"
		}
		return nil, fmt.Errorf("orm: %s: %s needs %s — add %s or set %s", in, r.Target.Type, strings.Join(missing, " and "), pronoun, strings.Join(fix, "/"))
	}
	ownerKey, err := r.Referenced(r.Owner, r.Index, "polymorphic "+r.Target.Type)
	if err != nil {
		return nil, fmt.Errorf("orm: %w", err)
	}
	kind := RelHasOne
	if r.Slice {
		kind = RelHasMany
	}
	return &Relation{
		GoName: r.Name, Kind: kind, Target: target,
		OwnerKey: ownerKey.Column, TargetKey: idCol,
		PolymorphicType: typeCol, PolymorphicValue: cmp.Or(spec.value, ownerTable),
		GoIndex: r.Index,
	}, nil
}

// relationOptions reads a relation field's options, keyed by canonical option
// name (scan.OptionKey): from its `orm:"..."` tag when it has one — where EVERY
// comma token is an option, there being no leading column name — else from its
// gorm tag. A key's presence counts even with an empty value (`orm:"m2m"`). A
// repeated option takes its last value, an alias and its canonical spelling
// (fk and foreignkey, m2m and many2many) counting as one option.
func relationOptions(sf reflect.StructField) map[scan.OptKey]string {
	kind, tag := scan.LookupTag(sf)
	entries := scan.ParseOptions(kind.Split(tag))
	opts := make(map[scan.OptKey]string, len(entries))
	for _, e := range entries {
		opts[e.Key] = e.Value
	}
	return opts
}

// polymorphic is what a polymorphic relation's tag says: the prefix of the target's id
// and type columns, or their names, and the constant the type column holds.
type polymorphic struct{ name, idCol, typeCol, value string }

// polymorphicSpec reads a polymorphic relation from a field's options.
// `polymorphic:Owner` declares that the target carries owner_id + owner_type
// columns (derived from the "Owner" prefix); polymorphicid / polymorphictype
// override those column names, and need no polymorphic: beside them when both are given;
// polymorphicvalue overrides the constant written to the type column. It returns ok=false
// when the field is not polymorphic.
func polymorphicSpec(opts map[scan.OptKey]string) (p polymorphic, ok bool) {
	p = polymorphic{opts[scan.OptPolymorphic], opts[scan.OptPolymorphicID], opts[scan.OptPolymorphicType], opts[scan.OptPolymorphicValue]}
	return p, p.name != "" || p.idCol != "" && p.typeCol != ""
}

// checkRelations returns an error when inserting v would silently leave out what one
// of its relation fields holds: the rows of a has-many, has-one or many-to-many, or a
// belongs-to whose foreign key is zero. A field named in Omit is left out on purpose,
// and under Only so is every relation. verb names the write.
func (r *repoCore) checkRelations(verb string, s *Schema, rv reflect.Value) error {
	if len(s.relations) == 0 || r.onlyCols != nil {
		return nil
	}
	for _, rel := range s.relations {
		if slices.Contains(r.omitCols, rel.GoName) {
			continue
		}
		fv, err := rv.FieldByIndexErr(rel.GoIndex)
		if err != nil || !holdsRelated(fv) { // an error: inside a nil embedded pointer
			continue
		}
		field := s.Type.Name() + "." + rel.GoName
		if rel.Kind != RelBelongsTo {
			return fmt.Errorf("orm: %s: %s (%s) is set, but an insert writes no related rows: CreateWithRelations inserts a new row with them, or create them on their own, link them and leave the field out with Omit(%q)",
				verb, field, rel.Kind, rel.GoName)
		}
		if fk := s.fieldByColumn(rel.OwnerKey); fk != nil && zeroKey(rv, fk) {
			return fmt.Errorf("orm: %s: %s (belongs-to) is set while its foreign key %s is zero: create the %s first and set %s to its key, or leave the field out with Omit(%q)",
				verb, field, fk.GoName, rel.Target.Name(), fk.GoName, rel.GoName)
		}
	}
	return nil
}

// holdsRelated reports whether the relation field fv holds a related value: a slice
// with elements, a pointer to a struct or a struct that is not zero.
func holdsRelated(fv reflect.Value) bool {
	held := pointed(fv)
	if held.Kind() == reflect.Slice {
		return held.Len() > 0
	}
	return held.IsValid() && (fv.Kind() == reflect.Pointer || !fv.IsZero())
}

// pointed returns the value that v, a pointer of any depth, points to, v itself when it is
// none, and the zero Value when there is a nil pointer on the way.
func pointed(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	return v
}

// zeroKey reports whether the key field f of the model value rv is zero, or a pointer
// that is nil or points to zero.
func zeroKey(rv reflect.Value, f *Field) bool {
	fv, err := rv.FieldByIndexErr(f.GoIndex)
	if err != nil {
		return true
	}
	for fv.Kind() == reflect.Pointer && !fv.IsNil() {
		fv = fv.Elem()
	}
	return fv.IsZero()
}
