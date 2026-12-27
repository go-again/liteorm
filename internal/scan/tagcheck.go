package scan

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// TagErrorOf returns what is wrong with the tags of the model t, or nil: an
// option of an orm tag that LiteORM doesn't know, an omitzero with nothing to store for a
// zero value, or an autocreatetime or autoupdatetime with a value they don't have. Two
// fields with one column are an error of it too. It is the part of ModelErrorOf that both
// front-ends report in the same words, each after a prefix of its own.
//
// What only the orm package has a use for is left to it: the relations, the indexes and
// the constraints. So is an unknown option of a field that is an association by a known
// one. A field that is one by its type alone counts here, since the option may be a
// misspelled one that makes it a column, such as codec:.
func TagErrorOf(t reflect.Type) error { return planForType(t).tagErr }

// refuse records err as the error of p's tags, unless there is one.
func (p *plan) refuse(err error) {
	if err != nil && p.tagErr == nil {
		p.tagErr = fmt.Errorf("model %s: %w", p.typ.Name(), err)
	}
}

// checkColumn returns the error of the field at index when a field of p before it has the
// column name too, in any letter case, or nil. A write would store one of the two, and a
// read would fill one.
func (p *plan) checkColumn(name string, index []int) error {
	for i := range p.fields {
		if f := &p.fields[i]; strings.EqualFold(f.db, name) {
			return fmt.Errorf("fields %s and %s both map to column %q; give one a distinct column name", FieldPath(p.typ, f.index), FieldPath(p.typ, index), name)
		}
	}
	return nil
}

// FieldPath names the field at index in t by its Go path through any embedded structs, such
// as "Base.Name".
func FieldPath(t reflect.Type, index []int) string {
	names := make([]string, len(index))
	for i, x := range index {
		f := derefType(t).Field(x)
		names[i], t = f.Name, f.Type
	}
	return strings.Join(names, ".")
}

// UnknownOption returns the error of the first option in sf's orm tag that LiteORM doesn't
// know, or nil. The first token of a column's tag is its name; every token of an embed's or
// an association's is an option. An option of an index on its own, such as priority:2, is
// one of a column that the orm package refuses. A gorm tag isn't checked: it carries many
// options LiteORM does not model.
func UnknownOption(sf reflect.StructField, column bool) error {
	kind, tag := LookupTag(sf)
	if kind != TagORM {
		return nil
	}
	entries := kind.Split(tag)
	if column {
		entries = entries[1:]
	}
	for _, o := range ParseOptions(entries) {
		if IsOption(o.Raw) || column && IsIndexOption(o.Raw) {
			continue
		}
		hint := ""
		if strings.ContainsAny(o.Raw, " ()<>=!'\"") {
			hint = " (the orm tag splits on commas: a check:, default: or type: value containing one needs the gorm tag)"
		}
		return fmt.Errorf("field %s: unknown orm tag option %q%s", sf.Name, o.Raw, hint)
	}
	return nil
}

// checkColumnTag returns what is wrong with the options opts of the column field sf, whose
// column is ci and has the name prefix embedPrefix, or nil.
func checkColumnTag(sf reflect.StructField, ci ColumnInfo, embedPrefix string, opts tagOptions) error {
	if err := UnknownOption(sf, true); err != nil {
		return err
	}
	for _, key := range []OptKey{OptAutoCreateTime, OptAutoUpdateTime} {
		if o, ok := opts.opts[key]; ok {
			if _, _, _, err := ParseAutoTime(opts.kind, o); err != nil {
				return fmt.Errorf("field %s: %s: %w", sf.Name, o, err)
			}
		}
	}
	// The option of an embedded struct's ID is for the struct's own table.
	embeddedID := embedPrefix != "" && ci.Name == "id" && !ci.PK
	generated := ci.PK && ci.Auto
	if omitsNothing(opts) && !generated && !embeddedID {
		return fmt.Errorf("field %s: omitzero needs a default: to store for a zero value, or an auto-increment primary key", sf.Name)
	}
	return nil
}

// omitsNothing reports whether opts are those of an orm tag with omitzero and no default.
func omitsNothing(opts tagOptions) bool {
	return opts.kind == TagORM && opts.on(OptOmitZero) && strings.TrimSpace(opts.value(OptDefault)) == ""
}

// checkPart returns the error of an omitzero without a default on f, a part of a
// composite key that the caller assigns, or nil.
func (p *plan) checkPart(f *field) error {
	if sf := p.typ.FieldByIndex(f.index); f.auto && omitsNothing(schemaOptions(sf)) {
		return errors.New("field " + sf.Name + ": omitzero needs a default: on part of a composite key")
	}
	return nil
}
