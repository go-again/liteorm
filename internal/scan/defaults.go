package scan

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// zeroRule is how an insert stores a column whose field holds its zero value.
type zeroRule uint8

const (
	zeroStored   zeroRule = iota // as it is
	zeroLeft                     // the column is left out, and the server's value read back
	zeroNull                     // default:null: NULL is written, the field left as it is
	zeroConstant                 // a constant: the field takes it, and it is written
)

// zeroDefault is the zeroRule of a column with the constant of a zeroConstant: a bool,
// int64, float64 or string.
type zeroDefault struct {
	rule  zeroRule
	value any
}

// zeroDefaultOf returns what an insert stores for the zero value of the field f, declared as
// sf with the options opts, when the tag asks for its default: with omitzero, or in a gorm
// tag, unless that has omitzero:false. An auto-increment column needs no default: the server
// assigns a key that isn't set.
func zeroDefaultOf(f *field, sf reflect.StructField, opts tagOptions) zeroDefault {
	asked := opts.kind == TagGorm
	if opts.has(OptOmitZero) {
		asked = opts.on(OptOmitZero)
	}
	def := strings.TrimSpace(opts.value(OptDefault))
	switch {
	case !asked:
	case f.auto && f.pk:
		return zeroDefault{rule: zeroLeft}
	case def != "" && !f.auto:
		if opts.kind == TagGorm && f.goType == "string" {
			def = GormTextDefault(def)
		}
		return parseZeroDefault(f, sf.Type, def)
	}
	return zeroDefault{}
}

// GormTextDefault returns the default v of a text column's gorm tag in the form an orm
// tag gives it. GORM takes a value with parentheses in it for an expression, where the
// orm tag needs parentheses around it.
func GormTextDefault(v string) string {
	t := strings.TrimSpace(v)
	if strings.Contains(t, "(") && strings.Contains(t, ")") && t[0] != '(' && t[0] != '\'' {
		return "(" + t + ")"
	}
	return v
}

// parseZeroDefault parses def, the default of the field f of type t. A constant is one t
// can hold and the server would store as the same value; anything else, such as a function
// call, a time or the default of a field with a codec, is the server's to evaluate.
func parseZeroDefault(f *field, t reflect.Type, def string) zeroDefault {
	if IsNullDefault(def) {
		return zeroDefault{rule: zeroNull}
	}
	if f.codec == nil {
		if c, ok := defaultConstant(f.goType, def); ok && setDefault(reflect.New(t).Elem(), c) {
			return zeroDefault{zeroConstant, c}
		}
	}
	return zeroDefault{rule: zeroLeft}
}

// defaultConstant reads v, the text of a column's default, as a constant of the class of
// goType, the canonical Go type of what the column stores; ok is false for an expression.
func defaultConstant(goType, v string) (c any, ok bool) {
	quoted := len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\''
	class := goclass.Of(goType)
	if class == goclass.Text {
		switch {
		case goType != "string" || strings.HasPrefix(v, "("):
			return nil, false
		case !strings.HasPrefix(v, "'"):
			return v, true // DDL quotes it as it stands
		}
		s := strings.ReplaceAll(v[1:max(1, len(v)-1)], "''", "\x00")
		if !quoted || strings.ContainsAny(s, `'\`) { // more than one literal, or a dialect's escape
			return nil, false
		}
		return strings.ReplaceAll(s, "\x00", "'"), true
	}
	if quoted {
		v = v[1 : len(v)-1]
	}
	var err error
	switch {
	case class == goclass.Bool:
		c, err = strconv.ParseBool(v)
	case class.Integer():
		c, err = strconv.ParseInt(v, 10, 64)
	case class == goclass.Float:
		c, err = strconv.ParseFloat(v, 64)
	default:
		return nil, false
	}
	return c, err == nil
}

// setDefault stores c, a constant of defaultConstant, in dst: a pointer gets a new
// value, a sql.Scanner scans c, and any other type takes it when it fits. It reports
// whether dst holds c.
func setDefault(dst reflect.Value, c any) bool {
	if sc, ok := reflect.TypeAssert[sql.Scanner](dst.Addr()); ok {
		return sc.Scan(c) == nil
	}
	v := reflect.ValueOf(c)
	switch {
	case dst.Kind() == reflect.Pointer:
		p := reflect.New(dst.Type().Elem())
		if !setDefault(p.Elem(), c) {
			return false
		}
		dst.Set(p)
	case v.CanInt() && dst.CanInt() && !dst.OverflowInt(v.Int()):
		dst.SetInt(v.Int())
	case v.CanInt() && dst.CanUint() && v.Int() >= 0 && !dst.OverflowUint(uint64(v.Int())):
		dst.SetUint(uint64(v.Int()))
	case v.CanFloat() && dst.CanFloat() && !dst.OverflowFloat(v.Float()):
		dst.SetFloat(v.Float())
	case v.Kind() == dst.Kind() && v.CanConvert(dst.Type()):
		dst.Set(v.Convert(dst.Type()))
	default:
		return false
	}
	return true
}

// resolveZeroDefaults settles the rules of p's columns that depend on the rest of the model,
// after resolveCounters, and lists the columns with one. A counter that isn't set is the
// server's to assign, whatever its tag says. So is a key without a tag in a gormModel, one
// with a gorm tag on another column: gorm writes a key that is set.
func (p *plan) resolveZeroDefaults(gormModel bool) {
	keys := 0
	for i := range p.fields {
		if p.fields[i].pk {
			keys++
		}
	}
	for i := range p.fields {
		f := &p.fields[i]
		switch {
		case slices.Contains(p.counters, i):
			f.zero = zeroDefault{rule: zeroLeft}
		case f.pk && keys == 1 && f.auto && f.untagged && gormModel:
			f.zero = zeroDefault{rule: zeroLeft}
		}
		if f.zero.rule != zeroStored {
			p.zeroRules = append(p.zeroRules, i)
		}
	}
}

// HasZeroDefaults reports whether an insert of the model t stores something else for the zero
// value of one of its columns, or leaves the column out.
func HasZeroDefaults(t reflect.Type) bool { return len(planForType(t).zeroRules) > 0 }

// OmitsZero reports whether an insert of the model t stores the default of the column col for
// a zero field, and whether it leaves that to the server.
func OmitsZero(t reflect.Type, col string) (omits, left bool) {
	p := planForType(t)
	i, ok := p.byDB[col]
	if !ok {
		return false, false
	}
	return p.fields[i].zero.rule != zeroStored, p.fields[i].zero.rule == zeroLeft
}

// IsUnset reports whether the field of the struct rv for the column col stands for "not set"
// to an insert that has a rule for it: it holds the zero value, or is in a nil embedded
// pointer.
func IsUnset(rv reflect.Value, col string) bool {
	p := planForType(rv.Type())
	i, ok := p.byDB[col]
	return ok && !p.fields[i].isSet(rv)
}

// SettleZeros prepares the struct rv for an insert of the columns cols. It stores each
// default that is a constant in its field, when that isn't set, and appends to unset the
// columns that the insert leaves to the server: those with a default only the server knows,
// and the auto-increment ones, that aren't set. An auto-increment column that isn't the whole
// primary key is an error on a dialect that generates only such a key, as a detail to wrap.
func SettleZeros(d dialect.Dialect, rv reflect.Value, cols, unset []string) ([]string, error) {
	p := planForType(rv.Type())
	for _, i := range p.zeroRules {
		f := &p.fields[i]
		if f.zero.rule == zeroNull || f.isSet(rv) || !slices.Contains(cols, f.db) {
			continue
		}
		if f.zero.rule == zeroConstant {
			setDefault(fieldByIndexAlloc(rv, f.index), f.zero.value) // parseZeroDefault has tried it
			continue
		}
		if slices.Contains(p.counters, i) && !d.Features().Has(dialect.FeatIdentity) {
			why := "it is not the primary key"
			if f.pk {
				why = "it is only a part of the primary key"
			}
			return nil, fmt.Errorf("field %s of %s is not set, and %s can't generate it, because %s: set it before the insert", p.typ.FieldByIndex(f.index).Name, p.typ.Name(), d.Name(), why)
		}
		unset = append(unset, f.db)
	}
	return unset, nil
}

// EncodeInsertOf is EncodeValuesOf for an insert of the struct rv, after SettleZeros: it
// returns NULL for a field that isn't set and has default:null.
func EncodeInsertOf(d dialect.Dialect, rv reflect.Value, cols []string) ([]any, error) {
	p := planForType(rv.Type())
	vals, err := p.encode(d, rv, cols)
	if err != nil {
		return nil, err
	}
	for _, i := range p.zeroRules {
		f := &p.fields[i]
		if f.zero.rule != zeroNull || f.isSet(rv) {
			continue
		}
		if at := slices.Index(cols, f.db); at >= 0 {
			vals[at] = p.markArg(d, f.db, nil)
		}
	}
	return vals, nil
}
