package scan

import (
	"reflect"
	"slices"
	"strings"
)

// Shadowed is the set of the fields of a struct type that Go hides and a model leaves out:
// those promoted from an embedded struct where a less nested field has the same name,
// which is the one the program uses, when both would be the same column or both are
// associations. It holds their index paths; most types have none.
type Shadowed [][]int

// Has reports whether the field at the index path index is hidden.
func (s Shadowed) Has(index []int) bool {
	return len(s) > 0 && slices.ContainsFunc(s, func(h []int) bool { return slices.Equal(h, index) })
}

var shadowCache GenCache[reflect.Type, Shadowed]

// ShadowedIn returns the fields hidden in the struct type t.
func ShadowedIn(t reflect.Type) Shadowed {
	return shadowCache.Get(t, func() Shadowed { return findShadowed(t) })
}

func findShadowed(t reflect.Type) Shadowed {
	type column struct {
		name, field string
		scope       int // the named embed, or the model, that Go promotes the field to
		index       []int
	}
	var cols []column
	scopes := 0
	var walk func(t reflect.Type, index []int, prefix string, scope int, around []reflect.Type)
	walk = func(t reflect.Type, index []int, prefix string, scope int, around []reflect.Type) {
		if t.Kind() != reflect.Struct || slices.Contains(around, t) {
			return
		}
		around = append(around, t)
		for i := range t.NumField() {
			sf := t.Field(i)
			if !Flattened(sf) {
				continue
			}
			at := append(slices.Clone(index), i)
			if p, emb := EmbeddedInfo(sf); emb {
				in := scope
				if !sf.Anonymous {
					scopes++
					in = scopes
				}
				walk(derefType(sf.Type), at, prefix+p, in, around)
				continue
			}
			if IsRelationField(sf) {
				cols = append(cols, column{"", sf.Name, scope, at})
				continue
			}
			if ci, err := ResolveColumn(sf); err == nil && !ci.Skip {
				cols = append(cols, column{strings.ToLower(prefix + ci.Name), sf.Name, scope, at})
			}
		}
	}
	walk(t, nil, "", 0, nil)
	var hidden Shadowed
	for _, c := range cols {
		if slices.ContainsFunc(cols, func(o column) bool {
			return len(o.index) < len(c.index) && o.scope == c.scope && o.field == c.field && o.name == c.name
		}) {
			hidden = append(hidden, c.index)
		}
	}
	return hidden
}
