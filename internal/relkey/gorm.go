package relkey

import (
	"slices"

	"liteorm.org/internal/scan"
)

// guess is one of the shapes GORM tries for an association.
type guess uint8

const (
	// guessHas: the key is on the target, named after the owner's type.
	guessHas guess = iota
	// guessBelongsTo: the key is on the owner, named after the relation field.
	guessBelongsTo
	// guessEmbeddedBelongsTo: the key is in the embedded struct that holds the field,
	// named after the target's type.
	guessEmbeddedBelongsTo
	// guessEmbeddedHas: the key is on the target, named after the embedded struct that
	// holds the field, and refers to that struct's primary key.
	guessEmbeddedHas
)

// side is one side of a guess: the columns the key, or the one it refers to, is looked up
// among.
type side struct {
	m      *Model
	name   string  // the name of the side's type
	in     []int   // the side is the embedded struct at this index path, nil for the model
	pks    []Field // the side's primary key
	beside []int   // the relation field, when this side's type holds it
}

// find returns the side's column that GORM finds under the first of names it knows. A field
// with one of these Go names beside the relation field in an embedded struct comes before
// everything else.
func (s side) find(names []string) *Field {
	for _, name := range names {
		for i := len(s.beside) - 1; i > len(s.in); i-- {
			if f := s.m.at(s.beside[:i], name); f != nil {
				return f
			}
		}
	}
	for _, name := range names {
		if f := s.lookup(name); f != nil {
			return f
		}
	}
	return nil
}

// lookup returns the side's column that GORM finds under name: a column name, a Go field
// name, or the column name GORM derives from a Go field name, each without the prefix of
// the embedded struct that is the side.
func (s side) lookup(name string) *Field {
	prefix := s.m.prefix(s.in)
	if f := s.m.column(s.in, prefix+name); f != nil {
		return f
	}
	if f := s.m.named(s.in, name); f != nil {
		return f
	}
	return s.m.column(s.in, prefix+scan.GormNaming.Column(name))
}

// key returns the column a named foreign key refers to when the tag doesn't say: the
// primary key, or the id column among those of a composite one. It is nil for none.
func (s side) key() *Field {
	if len(s.pks) == 1 {
		return &s.pks[0]
	}
	if i := slices.IndexFunc(s.pks, func(f Field) bool { return f.Column == "id" }); i >= 0 {
		return &s.pks[i]
	}
	return nil
}

// AsGorm resolves the relation as GORM does; ok is false when GORM refuses the model. GORM
// looks for a has-one before a belongs-to, except for a type related to itself.
//
// A guess holds when the foreign key it looks for exists: the column the tag names, or one
// named after base and the key it refers to (CompanyCode for the key Code), or base and
// ID. The referenced key is the one the tag names, which has to exist too, else the primary
// key.
func (r *Relation) AsGorm() (k Keys, ok bool, err error) {
	order := []guess{guessHas, guessBelongsTo, guessEmbeddedBelongsTo, guessEmbeddedHas}
	switch {
	case r.Slice:
		order = []guess{guessHas, guessEmbeddedHas}
	case r.Self || r.BelongsToFirst:
		order = []guess{guessBelongsTo, guessEmbeddedBelongsTo, guessHas, guessEmbeddedHas}
	}
	owner := side{m: r.Owner, name: r.Owner.Type, pks: r.Owner.PKs(), beside: r.Index}
	target := side{m: r.Target, name: r.Target.Type, pks: r.Target.PKs()}
	if r.Self {
		target.beside = r.Index
	}
	for _, g := range order {
		holder := owner
		if g == guessEmbeddedBelongsTo || g == guessEmbeddedHas {
			if len(r.Index) < 2 {
				continue // not in an embedded struct
			}
			holder = embeddedSide(r.Owner, r.Index)
		}
		belongsTo := g == guessBelongsTo || g == guessEmbeddedBelongsTo
		primary, foreign := holder, target
		if belongsTo {
			primary, foreign = target, holder
		}
		base := primary.name
		if g == guessBelongsTo {
			base = r.Name
		}
		fk, ref, err := r.match(primary, foreign, base)
		if err != nil {
			return Keys{}, false, err
		}
		if fk == nil {
			continue
		}
		k := Keys{Kind: HasOne, ForeignKey: *fk, Referenced: *ref}
		switch {
		case belongsTo:
			k.Kind = BelongsTo
		case r.Slice:
			k.Kind = HasMany
		}
		return k, true, nil
	}
	return Keys{}, false, nil
}

// match returns the foreign key and the key it refers to for one guess, or nil when the
// guess doesn't hold.
func (r *Relation) match(primary, foreign side, base string) (fk, ref *Field, err error) {
	if r.References != "" {
		if ref = primary.lookup(r.References); ref == nil {
			return nil, nil, nil
		}
	}
	if r.ForeignKey != "" {
		if ref == nil {
			ref = primary.key()
		}
		if fk = foreign.lookup(r.ForeignKey); fk == nil || ref == nil {
			return nil, nil, nil
		}
		return fk, ref, nil
	}
	pks := primary.pks
	if ref != nil {
		pks = []Field{*ref}
	}
	for i, p := range pks {
		names := []string{base + p.GoName}
		if len(pks) == 1 {
			names = append(names, base+"ID", base+"Id", scan.GormNaming.Column(base+"ID"))
		}
		if fk = foreign.find(names); fk != nil {
			if len(pks) > 1 {
				return nil, nil, r.errf(r.Target.Type, "type %s has a composite primary key, of which %s holds a part; name the column to refer to in `references:`", primary.m.Label, fk.GoName)
			}
			return fk, &pks[i], nil
		}
	}
	return nil, nil, nil
}

// embeddedSide is the outermost embedded struct of m that holds the relation field at
// index.
func embeddedSide(m *Model, index []int) side {
	e := m.embed(index[:1])
	s := side{m: m, name: e.Type, in: e.Index, beside: index}
	for _, at := range e.PKs {
		if i := slices.IndexFunc(m.Fields, func(f Field) bool { return slices.Equal(f.Index, at) }); i >= 0 {
			s.pks = append(s.pks, m.Fields[i])
		}
	}
	return s
}
