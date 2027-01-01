package orm

import (
	"context"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/typedarg"
)

// fieldTypeChanged reports whether the live type of f's column differs from f's, as
// typeChanged compares them. The length of a binary column is ignored like that of a text
// one, though it decides the type's name: the type a binary field has without its size, or
// with one when it has none, is no change.
func fieldTypeChanged(d dialect.Dialect, f *Field, live string) bool {
	if lacksUnsigned(d, f, live) {
		return true
	}
	if !typeChanged(d, live, columnType(f, d)) || holdsUint32(d, f, live) || numericInteger(d, f, live) {
		return false
	}
	if declaredType(f, d) != "" || goclass.Of(f.dialField.GoType) != goclass.Bytes {
		return true
	}
	other := f.dialField
	if other.Size = 0; f.Size <= 0 {
		other.Size = 1
	}
	return typeChanged(d, live, d.ColumnType(&other))
}

// lacksUnsigned reports whether f declares a BIGINT UNSIGNED and its live column is a BIGINT
// with a sign, which holds the lower half of its numbers.
func lacksUnsigned(d dialect.Dialect, f *Field, live string) bool {
	n, ok := d.(typedarg.DeclaredTyper)
	c, comparable := d.(dialect.ColumnTypeCanonicalizer)
	if !ok || !comparable || unsigned(live) || n.DeclaredKind(declaredType(f, d)) != typedarg.Unsigned {
		return false
	}
	want, known := c.CanonicalColumnType(declaredType(f, d)) // not for SERIAL, which is more than a type
	have, _ := c.CanonicalColumnType(live)
	return known && want == have
}

// holdsUint32 reports whether f is a uint32 whose live column has 32 bits without a sign,
// which hold all of its values.
func holdsUint32(d dialect.Dialect, f *Field, live string) bool {
	return declaredType(f, d) == "" && f.dialField.GoType == "uint32" && unsigned(live) && !typeChanged(d, live, narrowType(d))
}

// numericInteger reports whether f, no key, is an integer or a boolean and live is NUMERIC on
// a database that stores the same values in either type: SQLite, where gorm gives a boolean a
// NUMERIC column. The key of a table is another matter, since only an INTEGER one numbers its
// rows.
func numericInteger(d dialect.Dialect, f *Field, live string) bool {
	c := goclass.Of(f.dialField.GoType)
	a, ok := d.(interface{ NumericHoldsInteger() bool })
	return ok && a.NumericHoldsInteger() && !f.PrimaryKey && (c.Integer() || c == goclass.Bool) &&
		strings.EqualFold(live, "numeric") && declaredType(f, d) == ""
}

// unsigned reports whether live, an integer type of the catalog, has no sign.
func unsigned(live string) bool { return strings.HasSuffix(strings.ToLower(live), " unsigned") }

// narrowType returns d's type of a 32-bit integer.
func narrowType(d dialect.Dialect) string { return d.ColumnType(&dialect.Field{GoType: "int32"}) }

// keyAsLive returns key, a key of table, as the columns that refer to it are to declare it:
// with the type its live column has, when that is one LiteORM gave the key's Go type in the
// past or an unsigned form of the key's own, since a server may refuse a foreign key between
// two different types. With constrained, which says that there is to be such a foreign key,
// any other live type is taken too, if the model wouldn't have made it and the catalog reports
// all of it. A key whose table doesn't exist yet, or whose column has any other type, is
// returned as it is.
func keyAsLive(ctx context.Context, sess liteorm.Session, table string, key *Field, constrained bool) (*Field, error) {
	d := sess.Dialect()
	now := fkColumnType(key, d)
	if !constrained && (declaredType(key, d) != "" || key.Codec != "") {
		return key, nil
	}
	cols, err := tryIntrospect(ctx, sess, table)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(cols, func(c ColumnInfo) bool { return strings.EqualFold(c.Name, key.Column) })
	if i < 0 {
		return key, nil
	}
	live, use := cols[i].Type, ""
	// A key that counts can have a wider type of its own than the columns that refer to it.
	foreign := constrained && typeChanged(d, live, now) && typeChanged(d, live, columnType(key, d))
	if _, full := d.(dialect.ColumnIntrospector); full && foreign && !wholeType(live) {
		if cols, err = IntrospectColumns(ctx, sess, table); err != nil {
			return nil, err
		}
		if i = slices.IndexFunc(cols, func(c ColumnInfo) bool { return strings.EqualFold(c.Name, key.Column) }); i >= 0 {
			live = cols[i].Type
		}
	}
	former := key.dialField
	if former.AutoIncrement, former.GoType = false, scan.GoTypeName(key.goType); former.GoType == "uint32" {
		former.GoType = "int32"
	}
	switch before := d.ColumnType(&former); {
	case foreign && wholeType(live):
		use = strings.ToUpper(live)
	case unsigned(live) && (!typeChanged(d, live, now) || holdsUint32(d, key, live)):
		use = strings.ToUpper(live)
	case typeChanged(d, live, now) && !typeChanged(d, live, before):
		use = before
	default:
		return key, nil
	}
	k := *key
	k.sqlType, k.typeNamed, k.precise, k.AutoIncrement, k.dialField.AutoIncrement = use, false, nil, false, false
	return &k, nil
}

// wholeType reports whether live, the type of a column as the catalog reports it, is all of
// its type: a CHARACTER that comes without its length would be a column of one character.
func wholeType(live string) bool {
	name, _, sized := strings.Cut(strings.TrimSuffix(strings.ToLower(live), " unsigned"), "(")
	switch name {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "uuid", "uniqueidentifier":
		return true
	}
	return sized
}

// withKeyTypes returns s for the creation of columns, with each foreign key column of a
// belongs-to relation, and of the constraints fks, in the type of the live key it refers to
// (see keyAsLive), if the model gives both sides the same type. A column of text without a
// limit gets one for a constraint, whose servers accept none without. It returns s itself when
// that changes nothing.
func withKeyTypes(ctx context.Context, sess liteorm.Session, s *Schema, fks []foreignKey, creates func(*Field) bool) (*Schema, error) {
	d, out := sess.Dialect(), s
	refs := make([]foreignKey, 0, len(s.Relations)+len(fks))
	for _, rel := range relationsByName(s) {
		if rel.Kind == RelBelongsTo {
			refs = append(refs, s.foreignKey(rel))
		}
	}
	for n, fk := range slices.Concat(refs, fks) {
		i := slices.IndexFunc(s.Fields, func(f *Field) bool { return f.Column == fk.Column })
		if i < 0 || fk.key == nil || !creates(s.Fields[i]) || s.Fields[i].AutoIncrement || declaredType(s.Fields[i], d) != "" {
			continue
		}
		f := *s.Fields[i]
		bounded := f.longText && f.dialField.Size < 0 && fk.key.dialField.Size >= 0
		if bounded {
			f.dialField.Size = fk.key.dialField.Size
		}
		if typeChanged(d, columnType(&f, d), fkColumnType(fk.key, d)) {
			continue
		}
		live, err := keyAsLive(ctx, sess, fk.RefTable, fk.key, n >= len(refs))
		if err != nil {
			return nil, err
		}
		if live == fk.key && !bounded {
			continue
		}
		if out == s {
			c := *s
			c.Fields = slices.Clone(s.Fields)
			out = &c
		}
		if live != fk.key {
			f.sqlType, f.typeNamed, f.precise = live.sqlType, false, nil
		}
		out.Fields[i] = &f
	}
	return out, nil
}

// typeChanged reports whether a live column's type differs from the model's,
// comparing the dialect's canonical forms ([dialect.ColumnTypeCanonicalizer]) of
// the type liteorm's DDL emits and the type the catalog reports. It is
// conservative: an unrecognized type on either side, or a dialect that cannot
// canonicalize types, yields false (no change), because a missed change is a
// safe reviewable no-op while a false positive churns migrations. Size and
// precision are ignored, so it detects type changes (int → text), not width
// changes (varchar(100) → varchar(255)), except where the dialect's canonical
// form keeps them (MySQL keeps fractional-seconds precision, so datetime →
// datetime(6) is a change, and tells the BLOB sizes apart).
func typeChanged(d dialect.Dialect, dbType, modelType string) bool {
	c, ok := d.(dialect.ColumnTypeCanonicalizer)
	if !ok {
		return false
	}
	a, ka := c.CanonicalColumnType(dbType)
	b, kb := c.CanonicalColumnType(modelType)
	if !ka || !kb {
		return false
	}
	return a != b
}
