package orm

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// ForeignKeyAction is what a foreign key constraint makes the database do to the rows that
// refer to a row when that row is deleted ([Relation].OnDelete) or its key changes
// (OnUpdate). The zero value names no action, which the database takes as
// [ForeignKeyNoAction].
type ForeignKeyAction int

const (
	// ForeignKeyNoAction refuses the statement while rows refer to the row (NO ACTION).
	ForeignKeyNoAction ForeignKeyAction = iota + 1
	// ForeignKeyRestrict refuses it too, and at once even where the constraint is a
	// deferred one (RESTRICT). SQL Server doesn't have it.
	ForeignKeyRestrict
	// ForeignKeyCascade deletes the referring rows, or gives them the new key (CASCADE).
	ForeignKeyCascade
	// ForeignKeySetNull sets the referring columns to NULL (SET NULL).
	ForeignKeySetNull
	// ForeignKeySetDefault sets the referring columns to their defaults (SET DEFAULT).
	// MySQL and MariaDB accept the words and then refuse the statement.
	ForeignKeySetDefault
)

// foreignKeyActionNames are the actions' SQL spellings, indexed by action.
var foreignKeyActionNames = []string{"", "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT"}

// String returns the action's SQL spelling, such as "SET NULL"; the zero value renders
// as "" and a value outside the set as "ForeignKeyAction(n)".
func (a ForeignKeyAction) String() string {
	if a >= 0 && int(a) < len(foreignKeyActionNames) {
		return foreignKeyActionNames[a]
	}
	return "ForeignKeyAction(" + strconv.Itoa(int(a)) + ")"
}

// parseForeignKeyAction reads an action as a tag or a catalog spells it: in any letter
// case, with any spacing. ok is false for anything else, the empty text included.
func parseForeignKeyAction(text string) (a ForeignKeyAction, ok bool) {
	i := slices.Index(foreignKeyActionNames, strings.ToUpper(strings.Join(strings.Fields(text), " ")))
	return ForeignKeyAction(max(i, 0)), i > 0
}

// readConstraint sets what the options of rel's tag say about its foreign key constraint.
// The constraint: option asks for one whatever its value, apart from `-`, which refuses it
// even under WithForeignKeys. The value may name the actions as `OnDelete:CASCADE`, and so
// do the ondelete: and onupdate: options of an orm tag, which ask for the constraint too.
func (rel *Relation) readConstraint(kind scan.TagKind, opts map[scan.OptKey]string) error {
	value, tagged := opts[scan.OptConstraint]
	actions, err := scan.ConstraintActions(value)
	if err != nil {
		return err
	}
	if kind == scan.TagORM {
		for _, k := range []scan.OptKey{scan.OptOnDelete, scan.OptOnUpdate} {
			if v, ok := opts[k]; ok {
				actions[k] = v
			}
		}
	}
	if kind == scan.TagGorm {
		rel.constraintName = scan.ConstraintName(value)
	}
	rel.unconstrained = strings.TrimSpace(value) == "-"
	rel.Constraint = !rel.unconstrained && (tagged || len(actions) > 0)
	if rel.unconstrained && len(actions) > 0 {
		return fmt.Errorf("constraint:- asks for no foreign key constraint, so it can't have an action")
	}
	for k, to := range map[scan.OptKey]*ForeignKeyAction{scan.OptOnDelete: &rel.OnDelete, scan.OptOnUpdate: &rel.OnUpdate} {
		text, ok := actions[k]
		if !ok {
			continue
		}
		if *to, ok = parseForeignKeyAction(text); !ok {
			return fmt.Errorf("%s:%s is no foreign key action; the actions are %s", scan.ConstraintActionNames[k], text, strings.Join(foreignKeyActionNames[1:], ", "))
		}
	}
	return nil
}

// foreignKey is a FOREIGN KEY (Column) REFERENCES RefTable (RefColumn) constraint the
// model asks for on a table.
type foreignKey struct {
	Column    string
	RefTable  string
	RefColumn string
	OnDelete  ForeignKeyAction
	OnUpdate  ForeignKeyAction
	name      string       // the constraint's name in full, "" when the database picks one
	generated bool         // name was derived, not given in a tag
	source    string       // the relation that asks for it, as Model.Field
	declared  bool         // by the relation's tag, not by WithForeignKeys
	key       *Field       // the referenced key, nil when its model has no such column
	ref       reflect.Type // the model of RefTable
	noTable   bool         // RefTable didn't exist when the constraint was planned
}

// sameKey reports whether two constraints of one table are between the same columns.
func (fk foreignKey) sameKey(o foreignKey) bool {
	return fk.Column == o.Column && fk.RefTable == o.RefTable && fk.RefColumn == o.RefColumn
}

// nameAfter gives the constraint the name of rel, a relation of s, that GORM would: the one
// in the relation's gorm tag, else fk_<table>_<relation>. A belongs-to whose target has a
// has-many or has-one over the same key leaves the name to that relation, whichever of the two
// declares the constraint. Without GormNaming the constraint keeps no name.
func (fk *foreignKey) nameAfter(s *Schema, rel *Relation) {
	if scan.ActiveNaming() != scan.GormNaming {
		return
	}
	if rel.Kind == RelBelongsTo {
		if t, err := schemaOf(rel.Target); err == nil {
			reverse := func(r *Relation) bool {
				return (r.Kind == RelHasMany || r.Kind == RelHasOne) && r.PolymorphicType == "" && !r.unconstrained &&
					r.Target == s.Type && r.OwnerKey == rel.TargetKey && r.TargetKey == rel.OwnerKey
			}
			rels := relationsByName(t)
			if i := slices.IndexFunc(rels, reverse); i >= 0 {
				s, rel = t, rels[i]
			}
		}
	}
	fk.name, fk.generated = rel.constraintName, false
	if fk.name == "" {
		fk.name, fk.generated = scan.GormForeignKeyName(s.Table, rel.GoName), true
	}
}

// nameOn returns the name the constraint is created under on d: a derived one is shortened
// (see generatedNameOn), one given in a tag is used as it is.
func (fk foreignKey) nameOn(d dialect.Dialect) string {
	if !fk.generated {
		return fk.name
	}
	return generatedNameOn(fk.name, d)
}

// sql renders the constraint as a clause of a CREATE TABLE.
func (fk foreignKey) sql(d dialect.Dialect) string {
	var b strings.Builder
	if name := fk.nameOn(d); name != "" {
		b.WriteString("CONSTRAINT ")
		b.Write(d.QuoteIdent(nil, name))
		b.WriteByte(' ')
	}
	b.WriteString("FOREIGN KEY (")
	b.Write(d.QuoteIdent(nil, fk.Column))
	b.WriteString(") REFERENCES ")
	b.Write(d.QuoteIdent(nil, fk.RefTable))
	b.WriteString(" (")
	b.Write(d.QuoteIdent(nil, fk.RefColumn))
	b.WriteByte(')')
	b.WriteString(actionClauses(fk.OnDelete, fk.OnUpdate))
	return b.String()
}

// actionClauses renders the clauses of the actions that are named.
func actionClauses(onDelete, onUpdate ForeignKeyAction) string {
	var s string
	if onDelete != 0 {
		s = " ON DELETE " + onDelete.String()
	}
	if onUpdate != 0 {
		s += " ON UPDATE " + onUpdate.String()
	}
	return s
}

// foreignKeyList collects the constraints of one table, one for each pair of columns.
type foreignKeyList struct {
	table   string
	keys    []foreignKey
	refused []foreignKey // those a relation's constraint:- refuses
}

// add adds the constraint, or adds to the one between the same columns what fk names and
// that one doesn't. Two relations that name different actions are an error.
func (l *foreignKeyList) add(fk foreignKey) error {
	i := slices.IndexFunc(l.keys, fk.sameKey)
	if i < 0 {
		l.keys = append(l.keys, fk)
		return nil
	}
	had := &l.keys[i]
	for _, a := range []struct {
		clause string
		have   *ForeignKeyAction
		want   ForeignKeyAction
	}{{"ON DELETE", &had.OnDelete, fk.OnDelete}, {"ON UPDATE", &had.OnUpdate, fk.OnUpdate}} {
		if *a.have != 0 && a.want != 0 && *a.have != a.want {
			return fmt.Errorf("orm: %s and %s declare the same foreign key, %s.%s, with different actions: %s %s and %s", had.source, fk.source, l.table, fk.Column, a.clause, *a.have, a.want)
		}
		*a.have = cmp.Or(*a.have, a.want)
	}
	had.declared = had.declared || fk.declared
	return nil
}

// relationsByName returns the relations of s in the order of their names.
func relationsByName(s *Schema) []*Relation {
	rels := make([]*Relation, 0, len(s.Relations))
	for _, name := range slices.Sorted(maps.Keys(s.Relations)) {
		rels = append(rels, s.Relations[name])
	}
	return rels
}

// foreignKey returns the constraint that relation rel of s declares, for the kinds that have
// one foreign key: on the table of s for a belongs-to, else on the target's.
func (s *Schema) foreignKey(rel *Relation) foreignKey {
	fk := foreignKey{OnDelete: rel.OnDelete, OnUpdate: rel.OnUpdate, source: s.Type.Name() + "." + rel.GoName, declared: rel.Constraint}
	if rel.Kind == RelBelongsTo {
		fk.Column, fk.RefTable, fk.RefColumn = rel.OwnerKey, scan.TableNameOf(rel.Target), rel.TargetKey
		fk.key, fk.ref = columnsOnly(rel.Target).fieldByColumn(rel.TargetKey), rel.Target
	} else {
		fk.Column, fk.RefTable, fk.RefColumn = rel.TargetKey, s.Table, rel.OwnerKey
		fk.key, fk.ref = s.fieldByColumn(rel.OwnerKey), s.Type
	}
	fk.nameAfter(s, rel)
	return fk
}

// joinForeignKeys returns the two constraints that the many-to-many relation rel of s
// declares on its join table. Under GormNaming they have GORM's names, after the types the
// columns refer to, or after the field for the target's when both types have one name. The
// name in a tag is not used: one name can't be that of two constraints.
func (s *Schema) joinForeignKeys(rel *Relation) [2]foreignKey {
	base := foreignKey{OnDelete: rel.OnDelete, OnUpdate: rel.OnUpdate, source: s.Type.Name() + "." + rel.GoName, declared: rel.Constraint}
	owner, target := base, base
	owner.Column, owner.RefTable, owner.RefColumn, owner.key = rel.OwnerFK, s.Table, rel.OwnerKey, s.fieldByColumn(rel.OwnerKey)
	target.Column, target.RefTable, target.RefColumn = rel.TargetFK, scan.TableNameOf(rel.Target), rel.TargetKey
	target.key = columnsOnly(rel.Target).fieldByColumn(rel.TargetKey)
	owner.ref, target.ref = s.Type, rel.Target
	if scan.ActiveNaming() == scan.GormNaming {
		ownerName, targetName := s.Type.Name(), rel.Target.Name()
		if ownerName == targetName {
			targetName = rel.GoName
		}
		owner.name, owner.generated = scan.GormForeignKeyName(rel.JoinTable, ownerName), true
		target.name, target.generated = scan.GormForeignKeyName(rel.JoinTable, targetName), true
	}
	return [2]foreignKey{owner, target}
}

// relatives returns the models whose tags can declare a constraint on a table that s
// describes: s, the targets of its relations of the given kind, and the models migrated
// with it. A target whose own model is invalid is left out: its migration returns the error.
func relatives(s *Schema, kind RelKind, cfg migrateConfig) []*Schema {
	out := []*Schema{s}
	add := func(o *Schema) {
		if !slices.ContainsFunc(out, func(have *Schema) bool { return have.Type == o.Type }) {
			out = append(out, o)
		}
	}
	for _, rel := range relationsByName(s) {
		if rel.Kind == kind {
			if t, err := schemaOf(rel.Target); err == nil {
				add(t)
			}
		}
	}
	for _, o := range cfg.models {
		add(o)
	}
	return out
}

// foreignKeysFor collects the constraints on the table of s: those of its belongs-to
// relations, all of them with WithForeignKeys, else those whose tag asks for one; and those
// that the has-many, has-one and many-to-many relations of its relatives declare on it. They
// are sorted by column, so that the DDL is stable.
func foreignKeysFor(s *Schema, cfg migrateConfig) ([]foreignKey, error) {
	l := foreignKeyList{table: s.Table}
	for _, rel := range relationsByName(s) {
		if rel.Kind != RelBelongsTo {
			continue
		}
		fk := s.foreignKey(rel)
		if rel.unconstrained {
			l.refused = append(l.refused, fk)
		} else if rel.Constraint || cfg.foreignKeys {
			if err := l.add(fk); err != nil {
				return nil, err
			}
		}
	}
	for _, o := range relatives(s, RelBelongsTo, cfg) {
		for _, rel := range relationsByName(o) {
			var fks []foreignKey
			switch {
			case !rel.Constraint && !rel.unconstrained, rel.PolymorphicType != "", rel.Kind == RelBelongsTo:
			case rel.Kind == RelManyToMany && rel.JoinTable == s.Table:
				join := o.joinForeignKeys(rel)
				fks = join[:]
			case rel.Kind != RelManyToMany && scan.TableNameOf(rel.Target) == s.Table:
				fks = []foreignKey{o.foreignKey(rel)}
			}
			if rel.unconstrained {
				l.refused = append(l.refused, fks...)
				continue
			}
			for _, fk := range fks {
				if err := l.add(fk); err != nil {
					return nil, err
				}
			}
		}
	}
	l.keys = slices.DeleteFunc(l.keys, func(fk foreignKey) bool {
		return !fk.declared && slices.ContainsFunc(l.refused, fk.sameKey)
	})
	slices.SortStableFunc(l.keys, func(a, b foreignKey) int {
		return cmp.Or(strings.Compare(a.Column, b.Column), strings.Compare(a.RefTable, b.RefTable))
	})
	return l.keys, nil
}

// joinTableForeignKeys returns the constraints on the join table of the many-to-many
// relation rel of s: none unless its tag, or that of another relation through the same table,
// asks for them.
func joinTableForeignKeys(s *Schema, rel *Relation, cfg migrateConfig) ([]foreignKey, error) {
	l := foreignKeyList{table: rel.JoinTable}
	for _, o := range relatives(s, RelManyToMany, cfg) {
		for _, r := range relationsByName(o) {
			if r.Kind != RelManyToMany || !r.Constraint || r.JoinTable != rel.JoinTable {
				continue
			}
			for _, fk := range o.joinForeignKeys(r) {
				if err := l.add(fk); err != nil {
					return nil, err
				}
			}
		}
	}
	return l.keys, nil
}

// checkForeignKeys returns an error when a constraint can't do on table what it says: an
// action the dialect doesn't have, or SET NULL on a column that is never NULL.
func checkForeignKeys(d dialect.Dialect, table string, fks []foreignKey, notNull func(column string) bool) error {
	for _, fk := range fks {
		for _, a := range []ForeignKeyAction{fk.OnDelete, fk.OnUpdate} {
			instead := ""
			switch {
			case a == ForeignKeyRestrict && !sqlgen.SchemaRules(d).ForeignKeyRestrict:
				instead = "; NO ACTION refuses the statement too"
			case a == ForeignKeySetDefault && !sqlgen.SchemaRules(d).ForeignKeySetDefault:
			case a == ForeignKeySetNull && notNull(fk.Column):
				return fmt.Errorf("orm: %s: the foreign key %s.%s can't have the action %s, because the column is NOT NULL", fk.source, table, fk.Column, a)
			default:
				continue
			}
			return fmt.Errorf("orm: %s: %s has no foreign key action %s%s", fk.source, d.Name(), a, instead)
		}
	}
	return nil
}

// findMissingTables notes on each constraint whether the table it refers to exists; table, on
// which the constraints are, counts as one that does.
func findMissingTables(ctx context.Context, sess liteorm.Session, fks []foreignKey, tables ...string) error {
	for i, fk := range fks {
		if slices.Contains(tables, fk.RefTable) {
			continue
		}
		cols, err := tryIntrospect(ctx, sess, fk.RefTable)
		if err != nil {
			return err
		}
		fks[i].noTable = len(cols) == 0
	}
	return nil
}

// checkReferencedKeys returns an error when one of fks, constraints on table, refers to a
// column that several rows may have one value in: a part of a composite key, or a column
// without a unique index of its own over every row. Most servers refuse such a constraint.
// SQLite takes it and then refuses each write to either table, and MariaDB deletes the
// referring rows with the first of the rows they refer to. What counts is the table as it is,
// or the model where the table doesn't exist yet or the call changes it, as migrates says.
func checkReferencedKeys(ctx context.Context, sess liteorm.Session, table string, fks []foreignKey, migrates func(table string) bool) error {
	for _, fk := range fks {
		s, err := schemaOf(fk.ref)
		if err != nil {
			continue // the migration of that model returns the error
		}
		if len(s.PKs) == 1 && s.PKs[0].Column == fk.RefColumn {
			continue
		}
		unique, why, err := s.uniqueAlone(sess.Dialect(), fk.RefColumn)
		if err != nil {
			return err
		}
		if unique {
			if fk.noTable || migrates(fk.RefTable) {
				continue
			}
			why = "the table lacks the unique index that its model has; migrate " + s.Type.Name() + " first"
		}
		if !fk.noTable {
			live, known, err := liveUniqueAlone(ctx, sess, fk.RefTable, fk.RefColumn)
			if err != nil {
				return err
			}
			if live || !known {
				continue
			}
		}
		return fmt.Errorf("orm: %s: the foreign key %s.%s can't refer to %s.%s, which may hold one value in several rows: %s", fk.source, table, fk.Column, fk.RefTable, fk.RefColumn, why)
	}
	return nil
}

// refersToOwnIndex reports whether fk, a constraint on the table of s, refers to a column of
// the same table other than its primary key.
func (s *Schema) refersToOwnIndex(fk foreignKey) bool {
	return fk.RefTable == s.Table && (len(s.PKs) != 1 || s.PKs[0].Column != fk.RefColumn)
}

// uniqueAlone reports whether the model gives the column col a unique index of its own over
// every row on d, and if not, why, for an error.
func (s *Schema) uniqueAlone(d dialect.Dialect, col string) (unique bool, why string, err error) {
	specs, err := modelIndexSpecs(s, d)
	if err != nil {
		return false, "", err
	}
	why = "give it a unique index of its own"
	if slices.ContainsFunc(s.PKs, func(f *Field) bool { return f.Column == col }) {
		why = "it is only a part of the primary key; " + why
	}
	why += ", or declare the relation without the constraint"
	for i, spec := range specs {
		if !spec.Unique || len(spec.Columns) != 1 || spec.Columns[0] != col || spec.prefix(0) > 0 {
			continue
		}
		switch {
		case spec.Where == "":
			return true, "", nil
		case s.Indexes[i].Where != "":
			why = "its unique index " + spec.Name + " holds only the rows WHERE " + s.Indexes[i].Where
		case s.Indexes[i].LiveRowsOnly && liveRowsScoped(d):
			why = "its unique index " + spec.Name + " leaves out the soft-deleted rows; tag it uniqueindex::includedeleted"
		default:
			why = "its unique index " + spec.Name + " leaves out the NULLs on " + d.Name() + "; tag the column notnull"
		}
	}
	return false, why, nil
}

// liveUniqueAlone reports whether col is the whole primary key of the live table, or has a
// unique index of its own over every row. known is false when the dialect doesn't tell.
func liveUniqueAlone(ctx context.Context, sess liteorm.Session, table, col string) (unique, known bool, err error) {
	if _, ok := sess.Dialect().(dialect.IndexDefinitionIntrospector); !ok {
		return false, false, nil
	}
	cols, err := tryIntrospect(ctx, sess, table)
	if err != nil {
		return false, false, err
	}
	var key []string
	for _, c := range cols {
		if c.PKPos > 0 {
			key = append(key, c.Name)
		}
	}
	if len(key) == 1 && strings.EqualFold(key[0], col) {
		return true, true, nil
	}
	indexes, err := IntrospectIndexes(ctx, sess, table)
	if err != nil {
		return false, false, err
	}
	return slices.ContainsFunc(indexes, func(ix IndexInfo) bool {
		return ix.Unique && ix.Where == "" && !ix.Expression && !ix.otherKind && ix.prefix[0] == 0 && len(ix.Columns) == 1 && strings.EqualFold(ix.Columns[0], col)
	}), true, nil
}

// foreignKeyError is err, from the creation of table, with the constraints that the statement
// declared, since the server may name them by a name it made up, or not at all.
func foreignKeyError(d dialect.Dialect, table string, fks []foreignKey, err error) error {
	var list, missing []string
	for _, fk := range fks {
		list = append(list, fk.source+" "+fk.sql(d))
		if fk.noTable && !slices.Contains(missing, fk.RefTable) {
			missing = append(missing, fk.RefTable)
		}
	}
	hint := ""
	if len(missing) > 0 {
		hint = fmt.Sprintf(" (no table %s yet: migrate it first)", strings.Join(missing, ", "))
	}
	return fmt.Errorf("orm: create table %s with the foreign keys %s%s: %w", table, strings.Join(list, "; "), hint, err)
}

// addForeignKeyError is err, from the addition of the constraint fk to table.
func addForeignKeyError(table string, fk foreignKey, err error) error {
	return fmt.Errorf("orm: add to table %s the foreign key %s to %s.%s of %s: %w", table, fk.Column, fk.RefTable, fk.RefColumn, fk.source, err)
}

// foreignKeyDrift is a constraint that a relation's tag declares and that the existing table
// doesn't have as declared.
type foreignKeyDrift struct {
	table string
	want  foreignKey
	live  *ForeignKey // nil when the table has no such constraint
}

// String describes the difference for people.
func (f foreignKeyDrift) String() string {
	is := "the table has no such constraint"
	if f.live != nil {
		is = strings.TrimSpace("the constraint "+f.live.Name) + " of the table has" + cmp.Or(actionClauses(f.live.OnDelete, f.live.OnUpdate), " no action")
	}
	return fmt.Sprintf("foreign key %s.%s to %s.%s%s of %s: %s", f.table, f.want.Column, f.want.RefTable, f.want.RefColumn, actionClauses(f.want.OnDelete, f.want.OnUpdate), f.want.source, is)
}

func (f foreignKeyDrift) logAttrs() []slog.Attr {
	live := "none"
	if f.live != nil {
		live = "FOREIGN KEY" + actionClauses(f.live.OnDelete, f.live.OnUpdate)
	}
	attrs := []slog.Attr{
		slog.String("table", f.table), slog.String("column", f.want.Column), slog.String("references", f.want.RefTable+"."+f.want.RefColumn),
		slog.String("relation", f.want.source), slog.String("model", "FOREIGN KEY"+actionClauses(f.want.OnDelete, f.want.OnUpdate)), slog.String("live", live),
	}
	if f.live != nil && f.live.Name != "" {
		attrs = append(attrs, slog.String("live_name", f.live.Name))
	}
	return attrs
}

// tableForeignKeys are the constraints the models declare on one table.
type tableForeignKeys struct {
	table   string
	keys    []foreignKey
	notNull func(column string) bool // whether the column is never NULL
}

// driftedForeignKeys compares the declared constraints with those of the catalog, which it
// reads only when there are any. Constraints that WithForeignKeys alone asks for, and a dialect
// that can't list foreign keys, yield nothing.
func driftedForeignKeys(ctx context.Context, sess liteorm.Session, tables []tableForeignKeys) ([]foreignKeyDrift, error) {
	if _, ok := sess.Dialect().(dialect.ForeignKeyIntrospector); !ok {
		return nil, nil
	}
	declared := func(t tableForeignKeys) bool {
		return slices.ContainsFunc(t.keys, func(fk foreignKey) bool { return fk.declared })
	}
	if !slices.ContainsFunc(tables, declared) {
		return nil, nil
	}
	live, err := liveForeignKeys(ctx, sess)
	if err != nil {
		return nil, err
	}
	return compareForeignKeys(tables, live, false), nil
}

// liveForeignKeys returns the constraints of the catalog by lower-cased table name, whose
// case some servers don't keep.
func liveForeignKeys(ctx context.Context, sess liteorm.Session) (map[string][]ForeignKey, error) {
	all, err := foreignKeysOf(ctx, sess)
	if err != nil {
		return nil, err
	}
	live := map[string][]ForeignKey{}
	for t, fks := range all {
		live[strings.ToLower(t)] = append(live[strings.ToLower(t)], fks...)
	}
	return live, nil
}

// compareForeignKeys returns the constraints of tables that the live ones differ from: the
// declared ones, and with undeclared also those that WithForeignKeys alone asks for and that
// are missing.
func compareForeignKeys(tables []tableForeignKeys, live map[string][]ForeignKey, undeclared bool) []foreignKeyDrift {
	var out []foreignKeyDrift
	for _, t := range tables {
		for _, fk := range t.keys {
			if !fk.declared && !undeclared {
				continue
			}
			drift := foreignKeyDrift{table: t.table, want: fk}
			same := false
			for _, l := range live[strings.ToLower(t.table)] {
				if !strings.EqualFold(l.FromColumn, fk.Column) || !strings.EqualFold(l.RefTable, fk.RefTable) || !strings.EqualFold(l.RefColumn, fk.RefColumn) {
					continue
				}
				drift.live = &l
				if same = sameAction(fk.OnDelete, l.OnDelete) && sameAction(fk.OnUpdate, l.OnUpdate); same {
					break
				}
			}
			if !same && (fk.declared || drift.live == nil) {
				out = append(out, drift)
			}
		}
	}
	return out
}

// sameAction reports whether a live constraint does what the model's action says. RESTRICT
// and NO ACTION count as one, since they refuse the same statements and the catalogs name the
// default either way. live is zero when the dialect doesn't report it.
func sameAction(model, live ForeignKeyAction) bool {
	refuses := func(a ForeignKeyAction) bool { return a <= ForeignKeyRestrict }
	return live == 0 || model == live || refuses(model) && refuses(live)
}

// childForeignKeys returns the constraints that the has-many and has-one relations of s
// declare on tables whose own migration can't know them: the target is not migrated in the
// same call, and has no belongs-to relation that leads back to s.
func childForeignKeys(s *Schema, cfg migrateConfig) []tableForeignKeys {
	var out []tableForeignKeys
	for _, rel := range relationsByName(s) {
		if !rel.Constraint || rel.Kind != RelHasMany && rel.Kind != RelHasOne {
			continue
		}
		table := scan.TableNameOf(rel.Target)
		if table == s.Table || cfg.migrates(table) {
			continue
		}
		if t, err := schemaOf(rel.Target); err == nil && slices.ContainsFunc(relatives(t, RelBelongsTo, migrateConfig{}), func(o *Schema) bool { return o.Type == s.Type }) {
			continue
		}
		out = append(out, tableForeignKeys{table: table, keys: []foreignKey{s.foreignKey(rel)}, notNull: columnsOnly(rel.Target).notNullColumn})
	}
	return out
}

// migrates reports whether the call also migrates the model of table.
func (c migrateConfig) migrates(table string) bool {
	return slices.ContainsFunc(c.models, func(o *Schema) bool { return o.Table == table })
}

// declaredForeignKeys returns the constraints that s declares on tables that exist: its own,
// the ones of childForeignKeys, and its join tables.
func declaredForeignKeys(ctx context.Context, sess liteorm.Session, s *Schema) ([]tableForeignKeys, error) {
	own, err := foreignKeysFor(s, migrateConfig{})
	if err != nil {
		return nil, err
	}
	out := append([]tableForeignKeys{{table: s.Table, keys: own}}, childForeignKeys(s, migrateConfig{})...)
	for _, rel := range relationsByName(s) {
		if rel.Kind != RelManyToMany {
			continue
		}
		fks, err := joinTableForeignKeys(s, rel, migrateConfig{})
		if err != nil {
			return nil, err
		}
		if len(fks) > 0 {
			out = append(out, tableForeignKeys{table: rel.JoinTable, keys: fks})
		}
	}
	existing := out[:1]
	for _, t := range out[1:] {
		cols, err := tryIntrospect(ctx, sess, t.table)
		if err != nil {
			return nil, err
		}
		if len(cols) > 0 {
			existing = append(existing, t)
		}
	}
	return existing, nil
}

// constraintsOfChildren returns the constraints of childForeignKeys, whose tables exist. It is
// an error when such a table doesn't exist yet, or s doesn't and nothing adds the constraint
// later: the table would be created, or was, without the constraint that s declares.
func constraintsOfChildren(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig, creating bool) ([]tableForeignKeys, error) {
	children := childForeignKeys(s, cfg)
	for _, c := range children {
		cols, err := tryIntrospect(ctx, sess, c.table)
		if err != nil {
			return nil, err
		}
		if creating && !cfg.missingForeignKeys || len(cols) == 0 {
			return nil, fmt.Errorf("orm: %s: its foreign key constraint is one of the table %s, whose own migration doesn't know it: migrate both models with AutoMigrateAll, %s first, or give the other model a belongs-to relation to %s", c.keys[0].source, c.table, s.Type.Name(), s.Type.Name())
		}
	}
	return children, nil
}
