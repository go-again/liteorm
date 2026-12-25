// Package relkey finds the keys that join the two sides of an association: which side
// holds the foreign key, its column, and the column it refers to. The orm schema builder
// asks it about a model's Go type, and the gorm porter about a model's source, so both
// read a relation the same way.
package relkey

import (
	"slices"
	"strings"

	"liteorm.org/internal/scan"
)

// Field is a column of a model.
type Field struct {
	GoName string // the Go field name
	Column string // the column name, with the prefix of the embedded structs it is in
	Index  []int  // its index path in the model, through embedded structs
	PK     bool   // it is (part of) the primary key
}

// Embed is a struct embedded in a model, at any depth.
type Embed struct {
	Index  []int   // its index path in the model
	Type   string  // its type's name
	Prefix string  // the prefix of its columns, those of the structs around it included
	PKs    [][]int // the index paths, in the model, of the fields that are its own primary key
}

// Model is a struct type as the inference of a relation's keys sees it.
type Model struct {
	Type   string // the type's name, which keys are named after
	Label  string // the type as an error shows it
	Fields []Field
	Embeds []Embed
}

// PKs returns the fields of m's primary key.
func (m *Model) PKs() []Field {
	var pks []Field
	for _, f := range m.Fields {
		if f.PK {
			pks = append(pks, f)
		}
	}
	return pks
}

// embed returns the embedded struct at the index path index.
func (m *Model) embed(index []int) Embed {
	i := slices.IndexFunc(m.Embeds, func(e Embed) bool { return slices.Equal(e.Index, index) })
	if i < 0 {
		return Embed{Index: index}
	}
	return m.Embeds[i]
}

// prefix returns the column prefix of the embedded struct at the index path in, "" for the
// model itself.
func (m *Model) prefix(in []int) string {
	if len(in) == 0 {
		return ""
	}
	return m.embed(in).Prefix
}

// under reports whether f is in the embedded struct at the index path in; every field is
// in the model itself, the empty path.
func (f *Field) under(in []int) bool {
	return len(f.Index) > len(in) && slices.Equal(f.Index[:len(in)], in)
}

// column returns the field with the column name col among those under in, or nil.
func (m *Model) column(in []int, col string) *Field {
	for i := range m.Fields {
		if f := &m.Fields[i]; f.Column == col && f.under(in) {
			return f
		}
	}
	return nil
}

// at returns the field called name that the struct at the index path in declares itself,
// or nil.
func (m *Model) at(in []int, name string) *Field {
	for i := range m.Fields {
		if f := &m.Fields[i]; f.GoName == name && len(f.Index) == len(in)+1 && f.under(in) {
			return f
		}
	}
	return nil
}

// named returns the field called name under in, or nil. The least nested one wins, and the
// last declared of several at one depth.
func (m *Model) named(in []int, name string) *Field {
	var found *Field
	for i := range m.Fields {
		if f := &m.Fields[i]; f.GoName == name && f.under(in) && (found == nil || len(f.Index) <= len(found.Index)) {
			found = f
		}
	}
	return found
}

// Lookup returns the field a tag names, by its Go field name or its column name, or nil.
// For a relation field at the index path beside, one beside it in an embedded struct wins,
// whose column name there is without the struct's prefix.
func (m *Model) Lookup(beside []int, name string) *Field {
	for i := len(beside) - 1; i > 0; i-- {
		in := beside[:i]
		if f := m.at(in, name); f != nil {
			return f
		}
		if f := m.column(in, m.prefix(in)+name); f != nil {
			return f
		}
	}
	if f := m.named(nil, name); f != nil {
		return f
	}
	return m.column(nil, name)
}

// nearest returns the field that is the key called after name: the one whose column is one
// of Candidates(n, name, "ID"), else the one whose Go name is <name>ID; nil when there is
// none. For a relation field at the index path beside it looks in the embedded struct that
// holds the field first, then outwards, so that structs embedded with a prefix each keep
// their own key. Two candidates in one place are an error.
func (m *Model) nearest(n scan.Naming, beside []int, name string) (*Field, error) {
	cands := Candidates(n, name, "ID")
	for i := max(len(beside)-1, 0); i >= 0; i-- {
		in := beside[:min(i, len(beside))]
		f, err := m.pick(in, cands, "foreign key")
		if f == nil && err == nil {
			f = m.at(in, name+"ID")
		}
		if f != nil || err != nil {
			return f, err
		}
	}
	return nil, nil
}

// Pick returns the field whose column is one of cands, nil when there is none, or an error
// naming both when there are two. what names the key in that error ("polymorphic id
// column").
func (m *Model) Pick(cands []string, what string) (*Field, error) { return m.pick(nil, cands, what) }

func (m *Model) pick(in []int, cands []string, what string) (*Field, error) {
	var found *Field
	for _, c := range cands {
		f := m.column(in, m.prefix(in)+c)
		if f == nil {
			continue
		}
		if found != nil {
			return nil, errAmbiguous(what, found.Column, f.Column)
		}
		found = f
	}
	return found, nil
}

// Candidates returns the column names a key named after the Go name name may have under the
// naming strategy n, with suffix "ID" (a foreign key or polymorphic id) or "Type" (a
// polymorphic type). Under GormNaming it is only GORM's name,
// GormNaming.Column(name+suffix): GPU -> "gp_uid", as GORM names a GPUID field. Under
// NativeNaming it is the native name ("gpu_id") followed by GORM's when that differs,
// because a field carrying a gorm tag resolves to GORM's name under either strategy.
func Candidates(n scan.Naming, name, suffix string) []string {
	gorm := scan.GormNaming.Column(name + suffix)
	if n == scan.GormNaming {
		return []string{gorm}
	}
	native := n.Column(name) + "_" + strings.ToLower(suffix)
	if native == gorm {
		return []string{native}
	}
	return []string{native, gorm}
}
