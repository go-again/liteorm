package gen

import (
	"fmt"
	"go/ast"
	"slices"
	"strings"

	"liteorm.org/internal/relkey"
	"liteorm.org/internal/scan"
)

// relationPort is what an association field's tag needs so that the port joins on the
// columns GORM joins on. The zero value needs nothing.
type relationPort struct {
	options []string    // orm options, each replacing one with the same key
	drop    scan.OptKey // an option the port leaves out, or ""
	gormTag string      // the content of the gorm tag the field needs instead of an orm tag
	note    string      // why gormTag, or what the port can't say
}

// portRelation compares how GORM reads the association field of st, a model or a struct
// flattened into models, whose gorm tag has the content gormContent, with how orm reads its
// port under native names. It returns the zero value for a target declared elsewhere, and
// one with only a note for a field that needs another tag in each model it is part of.
func (d *typeDecls) portRelation(st *ast.StructType, field *ast.Field, gormContent string) relationPort {
	if len(field.Names) != 1 {
		return relationPort{}
	}
	var first relationPort
	holders := d.holders(st)
	for i, h := range holders {
		p := d.portRelationIn(h, st, field, gormContent)
		if i == 0 {
			first = p
		} else if !slices.Equal(p.options, first.options) || p.gormTag != first.gormTag {
			return relationPort{note: fmt.Sprintf("%s: gorm joins it on other columns in each struct this one is embedded in, which one tag can't say; declare it in those structs", field.Names[0].Name)}
		}
	}
	return first
}

// holder is a model that a struct's fields are part of: the model itself, or one the
// struct is flattened into at the index path index.
type holder struct {
	model string
	index []int
}

// holders returns the models the fields of st are part of, in declaration order, st
// itself first when it is one.
func (d *typeDecls) holders(st *ast.StructType) []holder {
	var out []holder
	if model, ok := d.models[st]; ok {
		out = append(out, holder{model: model})
	}
	var walk func(model string, in *ast.StructType, index []int, seen map[string]bool)
	walk = func(model string, in *ast.StructType, index []int, seen map[string]bool) {
		for _, f := range in.Fields.List {
			name := d.typeName(f.Type)
			if fieldUse(f) != useEmbedded || d.structs[name] == nil || seen[name] {
				continue
			}
			at := append(slices.Clone(index), fieldIndex(in, f))
			embedded := d.structType(name)
			if embedded == st {
				out = append(out, holder{model, at})
			}
			seen[name] = true
			walk(model, embedded, at, seen)
			delete(seen, name)
		}
	}
	for _, model := range d.modelNames() {
		walk(model, d.structType(model), nil, map[string]bool{model: true})
	}
	return out
}

// portRelationIn is portRelation for the model h.
func (d *typeDecls) portRelationIn(h holder, st *ast.StructType, field *ast.Field, gormContent string) relationPort {
	model := h.model
	target := d.typeName(field.Type)
	if d.structs[target] == nil || columnKind(field.Type, d) == scalarColumn {
		return relationPort{}
	}
	opts := map[scan.OptKey]string{}
	for _, e := range gormEntries(gormContent) {
		opts[e.key] = e.value
	}
	if opts[scan.OptPolymorphic] != "" || opts[scan.OptPolymorphicID] != "" && opts[scan.OptPolymorphicType] != "" {
		if key := opts[scan.OptFK]; key != "" { // GORM names the owner's column there
			return relationPort{options: []string{string(scan.OptReferences) + ":" + key}, drop: scan.OptFK}
		}
		return relationPort{}
	}
	held := d.unalias(field.Type)
	for star, ok := held.(*ast.StarExpr); ok; star, ok = held.(*ast.StarExpr) {
		held = d.unalias(star.X)
	}
	_, slice := held.(*ast.ArrayType)
	ownerModel, _ := d.relationModel(model, map[string]bool{})
	targetModel, _ := d.relationModel(target, map[string]bool{})
	gorm := relkey.Relation{
		Owner: ownerModel, Target: targetModel, Self: model == target,
		Name: field.Names[0].Name, Index: append(slices.Clone(h.index), fieldIndex(st, field)), Slice: slice,
		Gorm: true, Naming: scan.GormNaming,
		ForeignKey: opts[scan.OptFK], References: opts[scan.OptReferences],
		BelongsToFirst: opts[scan.OptBelongsTo] != "",
	}
	port := gorm
	port.Gorm, port.Naming = false, scan.NativeNaming
	if table := opts[scan.OptM2M]; table != "" && slice {
		return portJoin(&gorm, &port, scan.GormJoinTable(table), relkey.GormJoinColumn(opts[scan.OptJoinFK]), relkey.GormJoinColumn(opts[scan.OptJoinRef]))
	}

	want, ok, err := gorm.AsGorm()
	if err != nil {
		return relationPort{note: err.Error()}
	}
	if !ok {
		// GORM refuses the field, or the key is in a struct embedded from elsewhere. Name
		// the has-one or has-many key orm wouldn't find there.
		if col := scan.GormNaming.Column(model + "ID"); gorm.ForeignKey == "" && col != scan.NativeNaming.Column(model)+"_id" {
			return relationPort{options: []string{string(scan.OptFK) + ":" + col}}
		}
		return relationPort{}
	}
	same := func() bool {
		got, err := port.Resolve()
		return err == nil && !got.ByType && got.Kind == want.Kind && got.ForeignKey.Column == want.ForeignKey.Column && got.Referenced.Column == want.Referenced.Column
	}
	base := model
	if want.Kind == relkey.BelongsTo {
		base = gorm.Name
	}
	// A key that only one of orm's two spellings finds is named, as the column is.
	if same() && (port.ForeignKey != "" || strings.HasSuffix(want.ForeignKey.Column, scan.NativeNaming.Column(base)+"_id")) {
		return relationPort{}
	}
	// Inside a struct embedded with a prefix, a name may find a column beside the field.
	for _, name := range []string{want.ForeignKey.Column, want.ForeignKey.GoName} {
		port.ForeignKey, port.References = name, gorm.References
		fk := string(scan.OptFK) + ":" + name
		if same() {
			return relationPort{options: []string{fk}}
		}
		port.References = want.Referenced.Column
		if same() {
			return relationPort{options: []string{fk, string(scan.OptReferences) + ":" + port.References}}
		}
	}
	keep := gormContent
	if keep == "" {
		keep = "foreignKey:" + want.ForeignKey.GoName
		gorm.ForeignKey = want.ForeignKey.GoName
		if got, ok, err := gorm.AsGorm(); err != nil || !ok || got.Kind != want.Kind {
			return relationPort{note: fmt.Sprintf("%s: gorm reads it as a %s through %s.%s, which no tag can say because %s has that column too; rename the column, or load the row yourself",
				gorm.Name, want.Kind, target, want.ForeignKey.GoName, model)}
		}
	}
	return relationPort{gormTag: keep, note: fmt.Sprintf("%s: gorm reads it as a %s through %s.%s; an orm tag would read it as a belongs-to, because %s has a column %s too, so it needs its gorm tag",
		gorm.Name, want.Kind, target, want.ForeignKey.GoName, model, want.ForeignKey.Column)}
}

// portJoin is portRelation for a many-to-many through the join table table, with the join
// columns the gorm tag names.
func portJoin(gorm, port *relkey.Relation, table, ownerFK, targetFK string) relationPort {
	want, err := gorm.ResolveJoin(table, ownerFK, targetFK)
	if err != nil {
		return relationPort{}
	}
	same := func(fk, ref string) bool {
		got, err := port.ResolveJoin(table, fk, ref)
		return err == nil && got.OwnerFK == want.OwnerFK && got.TargetFK == want.TargetFK
	}
	fk, ref := string(scan.OptJoinFK)+":"+want.OwnerFK, string(scan.OptJoinRef)+":"+want.TargetFK
	switch {
	case same(ownerFK, targetFK):
		return relationPort{}
	case same(ownerFK, want.TargetFK):
		return relationPort{options: []string{ref}}
	case same(want.OwnerFK, targetFK):
		return relationPort{options: []string{fk}}
	}
	return relationPort{options: []string{fk, ref}}
}

// setOptions returns the orm tag content of an association field, in which every part is
// an option, with opts added, each in place of one with the same key, and drop left out.
func setOptions(content string, opts []string, drop scan.OptKey) string {
	key := func(opt string) scan.OptKey {
		k, _, _ := strings.Cut(opt, ":")
		return scan.OptionKey(k)
	}
	kept := slices.DeleteFunc(strings.Split(content, ","), func(p string) bool {
		return key(p) == drop || slices.ContainsFunc(opts, func(o string) bool { return key(o) == key(p) })
	})
	return joinOptions(append(kept, opts...)...)
}

// fieldIndex returns the index of field in the struct type st as reflect counts it: a
// field for each name of a declaration.
func fieldIndex(st *ast.StructType, field *ast.Field) int {
	n := 0
	for _, f := range st.Fields.List {
		if f == field {
			break
		}
		n += max(len(f.Names), 1)
	}
	return n
}

// relationModel describes the columns of the struct name under the names GORM gives them,
// which are the ones its port has. A struct embedded from elsewhere can't be looked into:
// when the model has no key otherwise, it is taken to hold an ID, as gorm.Model does.
// byName is set when the key is one by its name only. seen ends embedding cycles.
func (d *typeDecls) relationModel(name string, seen map[string]bool) (m *relkey.Model, byName bool) {
	m = &relkey.Model{Type: name, Label: name}
	seen[name] = true
	defer delete(seen, name)
	st := d.structType(name)
	unknown := -1
	i := -1
	for _, f := range st.Fields.List {
		gormTag, _ := tagLookup(f, scan.TagGorm)
		if fieldUse(f) == useEmbedded {
			i++
			embedded := d.typeName(f.Type)
			switch {
			case d.isGormType(f.Type, gormModel):
				for j, col := range []string{"ID", "CreatedAt", "UpdatedAt", string(gormDeletedAt)} {
					m.Fields = append(m.Fields, relkey.Field{GoName: col, Column: scan.GormNaming.Column(col), Index: []int{i, j}})
				}
				m.Embeds = append(m.Embeds, relkey.Embed{Index: []int{i}, Type: string(gormModel), PKs: [][]int{{i, 0}}})
			case d.structs[embedded] == nil || seen[embedded]:
				unknown = i
			default:
				e, named := d.relationModel(embedded, seen)
				addEmbedded(m, e, named, i, embeddedPrefixOf(f))
			}
			continue
		}
		if gormSkips(gormEntries(gormTag)) || fieldUse(f) != useSerialized && d.isRelation(f) {
			i += len(f.Names)
			continue
		}
		for _, n := range f.Names {
			i++
			if n.IsExported() {
				m.Fields = append(m.Fields, relkey.Field{GoName: n.Name, Column: columnOf(f, n.Name), Index: []int{i}, PK: hasOption(f, scan.OptPK)})
			}
		}
	}
	if len(m.PKs()) == 0 {
		byName = true
		at := slices.IndexFunc(m.Fields, func(f relkey.Field) bool { return f.Column == "id" })
		if at < 0 && unknown >= 0 {
			at = len(m.Fields)
			m.Fields = append(m.Fields, relkey.Field{GoName: "ID", Column: "id", Index: []int{unknown, 0}})
		}
		if at >= 0 {
			m.Fields[at].PK = true
		} else { // the id a prefix renamed
			for i, f := range m.Fields {
				m.Fields[i].PK = slices.ContainsFunc(m.Embeds, func(e relkey.Embed) bool {
					return slices.ContainsFunc(e.PKs, func(pk []int) bool { return slices.Equal(pk, f.Index) })
				})
			}
		}
	}
	return m, byName
}

// addEmbedded adds the columns of e, a struct flattened into m by the field at index i
// with the column prefix prefix. A key e has by its name isn't one of m for that.
func addEmbedded(m, e *relkey.Model, byName bool, i int, prefix string) {
	in := func(index []int) []int { return append([]int{i}, index...) }
	self := relkey.Embed{Index: []int{i}, Type: e.Type, Prefix: prefix}
	for _, pk := range e.PKs() {
		self.PKs = append(self.PKs, in(pk.Index))
	}
	m.Embeds = append(m.Embeds, self)
	for _, s := range e.Embeds {
		s.Index, s.Prefix, s.PKs = in(s.Index), prefix+s.Prefix, slices.Clone(s.PKs)
		for j, pk := range s.PKs {
			s.PKs[j] = in(pk)
		}
		m.Embeds = append(m.Embeds, s)
	}
	for _, f := range e.Fields {
		f.Index, f.Column, f.PK = in(f.Index), prefix+f.Column, f.PK && !byName
		m.Fields = append(m.Fields, f)
	}
}

// columnOf returns the column of the field called name: the one its db, orm or gorm tag
// names, else GORM's.
func columnOf(f *ast.Field, name string) string {
	for _, kind := range []scan.TagKind{scan.TagDB, scan.TagORM} {
		if tag, ok := tagLookup(f, kind); ok {
			if col, _ := scan.ParseList(tag); col != "" {
				return strings.TrimPrefix(col, string(scan.OptColumn)+":")
			}
		}
	}
	gormTag, _ := tagLookup(f, scan.TagGorm)
	for _, e := range gormEntries(gormTag) {
		if e.key == scan.OptColumn && e.value != "" {
			return e.value
		}
	}
	return scan.GormNaming.Column(name)
}

// hasOption reports whether the orm tag of f, else its gorm tag, sets the flag key.
func hasOption(f *ast.Field, key scan.OptKey) bool {
	for _, kind := range []scan.TagKind{scan.TagORM, scan.TagGorm} {
		tag, ok := tagLookup(f, kind)
		if !ok {
			continue
		}
		on := false
		for _, o := range scan.ParseOptions(kind.Split(tag)) {
			if o.Key == key {
				on = kind.Flag(o)
			}
		}
		return on
	}
	return false
}

// embeddedPrefixOf returns the column prefix the tags of an embedded struct give.
func embeddedPrefixOf(f *ast.Field) string {
	for _, kind := range []scan.TagKind{scan.TagORM, scan.TagGorm} {
		tag, _ := tagLookup(f, kind)
		for _, o := range scan.ParseOptions(kind.Split(tag)) {
			if o.Key == scan.OptEmbeddedPrefix {
				return o.Value
			}
		}
	}
	return ""
}
