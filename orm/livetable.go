package orm

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/internal/livetable"
	"liteorm.org/internal/scan"
)

func init() {
	livetable.Indexes = liveIndexes
	livetable.Compare = compareModel
}

// liveIndexes is livetable.Indexes.
func liveIndexes(ctx context.Context, sess liteorm.Session, table string) ([]livetable.Index, error) {
	infos, err := IntrospectIndexes(ctx, sess, table)
	if err != nil {
		return nil, err
	}
	out := make([]livetable.Index, len(infos))
	for i, l := range infos {
		out[i] = livetable.Index{Name: l.Name, Columns: l.Columns, Desc: l.desc, Nulls: l.nullsOptions(), Prefix: l.prefix, Unique: l.Unique, Where: l.Where, Constraint: l.Constraint, Unlike: l.unlike()}
	}
	slices.SortFunc(out, func(a, b livetable.Index) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}

// nullsOptions returns the option of a tag that places the NULLs of each key column of l as
// they are, or "" where the dialect doesn't tell.
func (l IndexInfo) nullsOptions() []scan.IndexOptKey {
	out := make([]scan.IndexOptKey, len(l.nulls))
	for i, n := range l.nulls {
		switch {
		case n == nullsUnknown:
		case (n == nullsLow) == l.desc[i]:
			out[i] = scan.IndexOptNullsLast
		default:
			out[i] = scan.IndexOptNullsFirst
		}
	}
	return out
}

// unlike says what the live index l has that no index of a model can, or returns "".
func (l IndexInfo) unlike() string {
	p := l.properties
	switch {
	case l.otherKind:
		return "it is of another kind than a tag declares: " + cmp.Or(p.lost, "unnamed")
	case l.Expression:
		return "it has an expression in its key: " + strings.Join(l.Columns, ", ")
	}
	var has []string
	for i, o := range p.opts {
		if o != "" {
			has = append(has, l.Columns[i]+" "+o)
		}
	}
	for _, o := range slices.Concat([]string{p.kind, p.tail, p.lost}, p.rules) {
		if o != "" && !slices.ContainsFunc(has, func(h string) bool { return strings.Contains(h, o) }) {
			has = append(has, o)
		}
	}
	if len(has) == 0 {
		return ""
	}
	return "it has " + strings.Join(has, ", ")
}

// compareModel is livetable.Compare.
func compareModel(ctx context.Context, sess liteorm.Session, model reflect.Type, table string, indexes []string) (fit livetable.Fit, problem, err error) {
	s, problem := buildSchema(model)
	if problem != nil {
		return fit, problem, nil
	}
	s.Table = table
	if problem := s.storableOn(sess); problem != nil {
		return fit, problem, nil
	}
	ch, _, err := diffSchema(ctx, sess, s)
	if err != nil {
		return fit, nil, err
	}
	fit = livetable.Fit{Columns: map[string]livetable.Column{}, Differ: map[string]string{}}
	for _, f := range s.Fields {
		fit.Columns[f.Column] = livetable.Column{Type: columnType(f, sess.Dialect()), AutoIncrement: f.AutoIncrement}
	}
	for _, name := range indexes {
		if !slices.ContainsFunc(s.Indexes, func(ix Index) bool { return strings.EqualFold(ix.Name, name) }) {
			fit.Differ[strings.ToLower(name)] = "a model has no plain index on a column with a unique one"
		}
	}
	for _, ix := range ch.AddedIndexes {
		fit.Differ[strings.ToLower(ix.Name)] = "the table has none like the one a tag would declare"
	}
	for _, c := range ch.ChangedIndexes {
		fit.Differ[strings.ToLower(c.Model.Name)] = "a tag would declare another one: " + c.Difference
	}
	return fit, nil, nil
}
