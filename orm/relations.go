package orm

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"liteorm.org/internal/scan"
)

var colSetCache scan.GenCache[reflect.Type, map[string]bool]

// columnsOnly builds a columns-only schema (no relations) for t. The relation
// inference helpers use it so resolving a target type's columns/PK never
// recurses back into relation building.
func columnsOnly(t reflect.Type) *Schema {
	tmp := &Schema{Type: t, Relations: map[string]*Relation{}}
	// A misshaped tag surfaces when t's own schema resolves; here it only
	// truncates the column list.
	_ = walkColumns(t, nil, "", tmp)
	if len(tmp.PKs) == 1 { // mirror buildSchema's single-PK convenience for PK lookups
		tmp.PK = tmp.PKs[0]
	}
	return tmp
}

// columnSet returns the column names of t (no relations), cached. Used to verify
// inferred foreign keys exist on the referenced side.
func columnSet(t reflect.Type) map[string]bool {
	return colSetCache.Get(t, func() map[string]bool {
		tmp := columnsOnly(t)
		set := make(map[string]bool, len(tmp.Fields))
		for _, f := range tmp.Fields {
			set[f.Column] = true
		}
		return set
	})
}

func pkColumn(t reflect.Type) (string, bool) {
	tmp := columnsOnly(t)
	if tmp.PK != nil {
		return tmp.PK.Column, true
	}
	return "", false
}

func pkField(t reflect.Type) *Field {
	tmp := columnsOnly(t)
	return tmp.PK
}

var goNameCache scan.GenCache[reflect.Type, map[string]string] // Go field name -> column

func goNameColumns(t reflect.Type) map[string]string {
	return goNameCache.Get(t, func() map[string]string {
		tmp := columnsOnly(t)
		m := make(map[string]string, len(tmp.Fields))
		for _, f := range tmp.Fields {
			m[f.GoName] = f.Column
		}
		return m
	})
}

// resolveCol maps a foreignKey/references override to a column for type t. The
// override may be a column name OR a Go field name (gorm uses field names); a Go
// field-name match wins, else it is assumed to already be a column.
func resolveCol(t reflect.Type, nameOrField string) string {
	if nameOrField == "" {
		return ""
	}
	if col, ok := goNameColumns(t)[nameOrField]; ok {
		return col
	}
	return nameOrField
}

// inferRelation resolves an association field into a Relation, inferring the
// foreign key by convention (ownerType+"_id" / targetType+"_id") and HARD-ERRORING
// when the inferred key is absent — never a silent guess. Overridable via
// `orm:"fk:<col>"` / `orm:"references:<col>"` (or gorm foreignKey/references).
func inferRelation(owner reflect.Type, sf reflect.StructField, idx []int, s *Schema) (*Relation, error) {
	ft := sf.Type
	isSlice := ft.Kind() == reflect.Slice
	target := ft
	for target.Kind() == reflect.Pointer || target.Kind() == reflect.Slice {
		target = target.Elem()
	}
	fkOverride, refOverride := relTagOverride(sf)

	if name, idCol, typeCol, value, ok := polymorphicSpec(sf); ok {
		return inferPolymorphic(owner, target, sf, idx, s, isSlice, name, idCol, typeCol, value, refOverride)
	}

	if isSlice {
		if jt, ok := m2mTable(sf); ok {
			return inferM2M(owner, target, sf, idx, s, jt)
		}
		// has-many: the FK lives on the target, referencing the owner's PK.
		if s.PK == nil {
			return nil, fmt.Errorf("orm: %s.%s (has-many) needs a primary key on %s", owner.Name(), sf.Name, owner.Name())
		}
		ownerKey := s.PK.Column
		if refOverride != "" {
			ownerKey = resolveCol(owner, refOverride)
		}
		targetKey := resolveCol(target, fkOverride)
		cands := []string{targetKey}
		if targetKey == "" {
			cands = keyCandidates(owner.Name(), "ID")
		}
		targetKey, err := pickKey(columnSet(target), cands, "foreign key")
		if err != nil {
			return nil, fmt.Errorf("orm: %s.%s (has-many %s): %w on %s — set `orm:\"fk:<col>\"`", owner.Name(), sf.Name, target.Name(), err, target.Name())
		}
		if targetKey == "" {
			return nil, fmt.Errorf("orm: %s.%s (has-many %s): inferred foreign key %s not found on %s — add the column or set `orm:\"fk:<col>\"`",
				owner.Name(), sf.Name, target.Name(), describeKeys(cands), target.Name())
		}
		return &Relation{GoName: sf.Name, Kind: RelHasMany, Target: target, OwnerKey: ownerKey, TargetKey: targetKey, Index: idx, IsSlice: true}, nil
	}

	return inferSingular(owner, target, sf, idx, s, fkOverride, refOverride)
}

// inferSingular resolves a non-slice struct/pointer association into either
// belongs-to (the FK lives on the owner, referencing the target's PK) or has-one
// (the FK lives on the target, referencing the owner's PK). It prefers belongs-to
// when the owner carries the foreign key, and otherwise falls through to has-one —
// the owner-first resolution gorm uses. An fk/references override naturally routes
// to the right side: it is read against the owner for belongs-to and the target
// for has-one. A genuine miss is a hard error naming both possibilities, never a
// silent guess.
func inferSingular(owner, target reflect.Type, sf reflect.StructField, idx []int, s *Schema, fkOverride, refOverride string) (*Relation, error) {
	// belongs-to: the FK lives on the owner, referencing the target's PK.
	ownerFK := resolveCol(owner, fkOverride)
	ownerCands := []string{ownerFK}
	if ownerFK == "" {
		ownerCands = keyCandidates(target.Name(), "ID")
	}
	ownerFK, err := pickKey(columnSet(owner), ownerCands, "foreign key")
	if err != nil {
		return nil, fmt.Errorf("orm: %s.%s (belongs-to %s): %w on %s — set `orm:\"fk:<col>\"`", owner.Name(), sf.Name, target.Name(), err, owner.Name())
	}
	if ownerFK != "" {
		targetKey := resolveCol(target, refOverride)
		if targetKey == "" {
			pk, ok := pkColumn(target)
			if !ok {
				return nil, fmt.Errorf("orm: %s.%s (belongs-to %s) which has no primary key", owner.Name(), sf.Name, target.Name())
			}
			targetKey = pk
		}
		return &Relation{GoName: sf.Name, Kind: RelBelongsTo, Target: target, OwnerKey: ownerFK, TargetKey: targetKey, Index: idx, IsSlice: false, Constraint: relWantsConstraint(sf)}, nil
	}

	// has-one: the FK lives on the target, referencing the owner's PK.
	if s.PK == nil {
		return nil, fmt.Errorf("orm: %s.%s (has-one %s) needs a primary key on %s", owner.Name(), sf.Name, target.Name(), owner.Name())
	}
	ownerKey := s.PK.Column
	if refOverride != "" {
		ownerKey = resolveCol(owner, refOverride)
	}
	targetFK := resolveCol(target, fkOverride)
	targetCands := []string{targetFK}
	if targetFK == "" {
		targetCands = keyCandidates(owner.Name(), "ID")
	}
	targetFK, err = pickKey(columnSet(target), targetCands, "foreign key")
	if err != nil {
		return nil, fmt.Errorf("orm: %s.%s (has-one %s): %w on %s — set `orm:\"fk:<col>\"`", owner.Name(), sf.Name, target.Name(), err, target.Name())
	}
	if targetFK == "" {
		return nil, fmt.Errorf("orm: %s.%s (%s): no foreign key found — for belongs-to add %s on %s, for has-one add %s on %s, or set `orm:\"fk:<col>\"`",
			owner.Name(), sf.Name, target.Name(), describeKeys(ownerCands), owner.Name(), describeKeys(targetCands), target.Name())
	}
	return &Relation{GoName: sf.Name, Kind: RelHasOne, Target: target, OwnerKey: ownerKey, TargetKey: targetFK, Index: idx, IsSlice: false}, nil
}

// inferPolymorphic builds a polymorphic has-many (slice) or has-one (non-slice)
// relation: the target carries <name>_id + <name>_type columns, and loads/writes
// constrain the type column to a constant (the owner's table name by default) so
// one table can be owned by several owner types — gorm's `polymorphic:Owner`. The
// id/type columns are overridable (polymorphicId / polymorphicType) and the
// constant via polymorphicValue. A missing column on the target is a hard error
// naming both. The inverse direction (target.Owner resolving back to one of
// several owner types) is out of scope — see the associations guide.
func inferPolymorphic(owner, target reflect.Type, sf reflect.StructField, idx []int, s *Schema, isSlice bool, name, idCol, typeCol, value, refOverride string) (*Relation, error) {
	if s.PK == nil {
		return nil, fmt.Errorf("orm: %s.%s (polymorphic) needs a single primary key on %s", owner.Name(), sf.Name, owner.Name())
	}
	idCands, typeCands := keyCandidates(name, "ID"), keyCandidates(name, "Type")
	if idCol != "" {
		idCands = []string{resolveCol(target, idCol)}
	}
	if typeCol != "" {
		typeCands = []string{resolveCol(target, typeCol)}
	}
	cols := columnSet(target)
	idCol, err := pickKey(cols, idCands, "polymorphic id column")
	if err != nil {
		return nil, fmt.Errorf("orm: %s.%s (polymorphic %s): %w on %s — set polymorphicId", owner.Name(), sf.Name, target.Name(), err, target.Name())
	}
	typeCol, err = pickKey(cols, typeCands, "polymorphic type column")
	if err != nil {
		return nil, fmt.Errorf("orm: %s.%s (polymorphic %s): %w on %s — set polymorphicType", owner.Name(), sf.Name, target.Name(), err, target.Name())
	}
	var missing, fix []string
	if idCol == "" {
		missing = append(missing, "an id column "+describeKeys(idCands))
		fix = append(fix, "polymorphicId")
	}
	if typeCol == "" {
		missing = append(missing, "a type column "+describeKeys(typeCands))
		fix = append(fix, "polymorphicType")
	}
	if len(missing) > 0 {
		pronoun := "it"
		if len(missing) > 1 {
			pronoun = "them"
		}
		return nil, fmt.Errorf("orm: %s.%s (polymorphic %s): %s needs %s — add %s or set %s",
			owner.Name(), sf.Name, target.Name(), target.Name(), strings.Join(missing, " and "), pronoun, strings.Join(fix, "/"))
	}
	ownerKey := s.PK.Column
	if refOverride != "" {
		ownerKey = resolveCol(owner, refOverride)
	}
	if value == "" {
		value = s.Table
	}
	kind := RelHasOne
	if isSlice {
		kind = RelHasMany
	}
	return &Relation{
		GoName: sf.Name, Kind: kind, Target: target,
		OwnerKey: ownerKey, TargetKey: idCol,
		PolymorphicType: typeCol, PolymorphicValue: value,
		Index: idx, IsSlice: isSlice,
	}, nil
}

func inferM2M(owner, target reflect.Type, sf reflect.StructField, idx []int, s *Schema, jt string) (*Relation, error) {
	if s.PK == nil {
		return nil, fmt.Errorf("orm: %s.%s (many-to-many) needs a primary key on %s", owner.Name(), sf.Name, owner.Name())
	}
	tpk, ok := pkColumn(target)
	if !ok {
		return nil, fmt.Errorf("orm: %s.%s (many-to-many %s) which has no primary key", owner.Name(), sf.Name, target.Name())
	}
	ownerFK, targetFK := joinKeys(sf)
	// The join table has no model whose columns could be checked, so its key
	// names follow the relation field: GORM's when the field carries a gorm tag
	// or GormNaming is active, else native.
	n := scan.ActiveNaming()
	if _, ok := sf.Tag.Lookup("gorm"); ok {
		n = scan.GormNaming
	}
	if ownerFK == "" {
		ownerFK = keyCandidatesFor(n, owner.Name(), "ID")[0]
	}
	if targetFK == "" {
		targetFK = keyCandidatesFor(n, target.Name(), "ID")[0]
	}
	return &Relation{
		GoName: sf.Name, Kind: RelManyToMany, Target: target, Index: idx, IsSlice: true,
		OwnerKey: s.PK.Column, TargetKey: tpk,
		JoinTable: jt, OwnerFK: ownerFK, TargetFK: targetFK,
	}, nil
}

// relationOptions reads a relation field's options, keyed by canonical option
// name (scan.OptionKey): from its `orm:"..."` tag when it has one — where EVERY
// comma token is an option, there being no leading column name — else from its
// gorm tag. A key's presence counts even with an empty value (`orm:"m2m"`), but
// a non-empty value always beats an empty one. Among non-empty values, a later
// occurrence wins, except that in an orm tag the canonical spelling beats an
// alias wherever it appears (fk over foreignkey, m2m over many2many).
func relationOptions(sf reflect.StructField) map[string]string {
	type opt struct {
		v     string
		canon bool
	}
	opts := map[string]opt{}
	add := func(raw, v string, aliasLoses bool) {
		k := scan.OptionKey(raw)
		o := opt{strings.TrimSpace(v), !aliasLoses || strings.ToLower(strings.TrimSpace(raw)) == k}
		cur, ok := opts[k]
		switch {
		case !ok, cur.v == "":
		case o.v == "", cur.canon && !o.canon:
			return
		}
		opts[k] = o
	}
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		for o := range strings.SplitSeq(tag, ",") {
			if k, v, _ := strings.Cut(o, ":"); strings.TrimSpace(k) != "" {
				add(k, v, true)
			}
		}
	} else if tag, ok := sf.Tag.Lookup("gorm"); ok {
		for part := range strings.SplitSeq(tag, ";") {
			if k, v, _ := strings.Cut(part, ":"); strings.TrimSpace(k) != "" {
				add(k, v, false)
			}
		}
	}
	out := make(map[string]string, len(opts))
	for k, o := range opts {
		out[k] = o.v
	}
	return out
}

func m2mTable(sf reflect.StructField) (string, bool) {
	v, ok := relationOptions(sf)[scan.OptM2M]
	return v, ok
}

func joinKeys(sf reflect.StructField) (ownerFK, targetFK string) {
	o := relationOptions(sf)
	return o[scan.OptJoinFK], o[scan.OptJoinRef]
}

// polymorphicSpec reads a polymorphic relation tag from a field's orm or gorm
// tags. `polymorphic:Owner` declares that the target carries owner_id + owner_type
// columns (derived from the "Owner" prefix); polymorphicId / polymorphicType
// override those column names and polymorphicValue overrides the constant written
// to the type column. It returns ok=false when no polymorphic tag is present.
func polymorphicSpec(sf reflect.StructField) (name, idCol, typeCol, value string, ok bool) {
	m := relationOptions(sf)
	name = m[scan.OptPolymorphic]
	if name == "" {
		return "", "", "", "", false
	}
	return name, m[scan.OptPolymorphicID], m[scan.OptPolymorphicType], m[scan.OptPolymorphicValue], true
}

// relWantsConstraint reports whether a relation field opts into a FOREIGN KEY
// constraint via a `constraint:` tag (gorm spelling read too). The value is not
// interpreted — its presence is the opt-in.
func relWantsConstraint(sf reflect.StructField) bool {
	_, has := relationOptions(sf)[scan.OptConstraint]
	return has
}

// relTagOverride reads fk/references overrides from a relation field's tags. The
// values may be column names or Go field names (resolved later via resolveCol).
func relTagOverride(sf reflect.StructField) (fk, references string) {
	o := relationOptions(sf)
	return o[scan.OptFK], o[scan.OptReferences]
}

// keyCandidates returns the column names an inferred relation key may have,
// for a key named after the Go name name with suffix "ID" (a foreign key or
// polymorphic id) or "Type" (a polymorphic type). Under GormNaming it is only
// GORM's name, GormNaming.Column(name+suffix): GPU -> "gp_uid", as GORM names a
// GPUID field. Under NativeNaming it is the native name ("gpu_id") followed by
// GORM's when that differs, because a field carrying a gorm tag resolves to
// GORM's name under either strategy.
func keyCandidates(name, suffix string) []string {
	return keyCandidatesFor(scan.ActiveNaming(), name, suffix)
}

func keyCandidatesFor(n scan.Naming, name, suffix string) []string {
	gorm := scan.GormNaming.Column(name + suffix)
	if n == scan.GormNaming {
		return []string{gorm}
	}
	native := scan.NativeNaming.Column(name) + "_" + strings.ToLower(suffix)
	if native == gorm {
		return []string{native}
	}
	return []string{native, gorm}
}

// pickKey returns the candidate present in cols, "" when none is, or an error
// naming both when more than one is (the key is ambiguous). what names the key
// in that error ("foreign key", "polymorphic type column").
func pickKey(cols map[string]bool, cands []string, what string) (string, error) {
	var found []string
	for _, c := range cands {
		if c != "" && cols[c] {
			found = append(found, c)
		}
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("ambiguous %s: both %q and %q exist", what, found[0], found[1])
}

// describeKeys renders candidate key names for an error: "a" or `"a" or "b"`.
func describeKeys(cands []string) string {
	q := make([]string, len(cands))
	for i, c := range cands {
		q[i] = strconv.Quote(c)
	}
	return strings.Join(q, " or ")
}
