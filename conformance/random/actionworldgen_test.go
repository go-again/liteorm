package random_test

import (
	"fmt"
	"go/format"
	"os"
	"strings"
	"testing"
)

// An action world is a family of models whose foreign keys do something when a row goes or its
// key changes. Its versions have the same columns: the first has no constraint, the second the
// constraints, and the third other names for the tables and one column more.

// edge is a foreign key of an action world.
type edge struct {
	null, def bool   // the column can be NULL, and has a default
	del, upd  string // the actions, "" for one that the tags don't name
	sides     int    // which fields declare it: the belongs-to, the has-many, or each a part
	gorm      bool
}

type actionGen struct {
	*generator
	b     *strings.Builder
	w     int
	extra string // the action that not every database has
}

// edge makes the foreign key of a column. free means that the column is not a part of a key.
func (g actionGen) edge(free bool) edge {
	e := edge{null: free && g.chance(65), def: g.chance(40), sides: g.IntN(3), gorm: g.chance(40)}
	pick := func() string {
		list := []string{"cascade", "cascade", "no action"}
		if e.null {
			list = append(list, "set null", "set null")
		}
		if g.extra != "" {
			list = append(list, g.extra, g.extra, g.extra, g.extra)
		}
		return pickOne(g.generator, list...)
	}
	if g.chance(85) {
		e.del = pick()
	}
	if g.chance(70) {
		e.upd = pick()
	}
	return e
}

// column is the column of e, which refers to a key of the type typ.
func (g actionGen) column(field, col, typ string, e edge, more string) string {
	tag := col + sized(typ)
	if !e.null && more == "" {
		tag += ",notnull"
	}
	if e.def {
		tag += map[bool]string{true: ",default:v1", false: ",default:1"}[typ == "string"]
	}
	if e.null {
		typ = pointer(typ)
	}
	return fmt.Sprintf("\t%s %s `orm:\"%s%s\"`\n", field, typ, tag, more)
}

// relation is a field that joins on fk, and what it says of e. belongsTo is the side it is on.
func (g actionGen) relation(field, typ, fk, ref string, e edge, belongsTo bool) string {
	del, upd := e.del, e.upd
	switch {
	case e.sides == 0 && !belongsTo, e.sides == 1 && belongsTo:
		del, upd = "", ""
	case e.sides == 2 && belongsTo:
		upd = ""
	case e.sides == 2:
		del = ""
	}
	if !e.gorm {
		tag := "fk:" + snakeOf(fk)
		if ref != "" {
			tag += ",references:" + snakeOf(ref)
		}
		return fmt.Sprintf("\t%s %s `orm:\"%s%s\"`\n", field, typ, tag, actionOptions(del, upd))
	}
	tag := "foreignKey:" + fk
	if ref != "" {
		tag += ";references:" + ref
	}
	return fmt.Sprintf("\t%s %s `gorm:\"%s%s\"`\n", field, typ, tag, gormActions(del, upd))
}

func actionOptions(del, upd string) string {
	s := ""
	if del != "" {
		s = ",ondelete:" + del
	}
	if upd != "" {
		s += ",onupdate:" + upd
	}
	return s
}

func gormActions(del, upd string) string {
	var parts []string
	if upd != "" {
		parts = append(parts, "OnUpdate:"+strings.ToUpper(upd))
	}
	if del != "" {
		parts = append(parts, "OnDelete:"+strings.ToUpper(del))
	}
	if len(parts) == 0 {
		return ""
	}
	return ";constraint:" + strings.Join(parts, ",")
}

// snakeOf is the column of a field of these models.
func snakeOf(field string) string {
	var b strings.Builder
	for i, r := range field {
		if i > 0 && r >= 'A' && r <= 'Z' && field[i-1] >= 'a' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}

func (g actionGen) world() {
	composite := g.chance(40)
	ownerKey := pickOne(g.generator, "int64", "int64", "string", "uuid.UUID", "int32")
	itemKey := pickOne(g.generator, "int64", "int64", "string", "uint32")
	options := func(typ string) string {
		if sized(typ) != "" || typ == "uuid.UUID" {
			return sized(typ)
		}
		return pickOne(g.generator, "", ",noauto", ",noauto")
	}
	ownerOpts, itemOpts := options(ownerKey), options(itemKey)
	softOwner, softItem := g.chance(30), g.chance(30)
	secondKey := pickOne(g.generator, "int64", "int64", "uuid.UUID", "string")
	secondOpts := sized(secondKey)
	if secondKey == "int64" && g.chance(40) {
		secondOpts = ",autoincrement"
	}
	byID, bySlug := !composite, composite || g.chance(25)
	lines, tree, links, linkModel := g.chance(50), g.chance(50), g.chance(60), g.chance(50)
	eOwner, eSlug, eParent, eItem := g.edge(true), g.edge(true), g.edge(true), g.edge(!lines)
	eParent.null, eParent.def = true, false // the first has none
	if ownerKey == "uuid.UUID" {
		eOwner.def = false
	}
	eLink := g.edge(false)
	if g.extra == "" && g.chance(50) { // for SQL Server
		eParent.del, eParent.upd = "no action", ""
		if byID && bySlug {
			eSlug.del, eSlug.upd = "no action", "no action"
		}
	}
	for v := range 3 {
		owner, slug, parent, item, link := eOwner, eSlug, eParent, eItem, eLink
		if v == 0 {
			for _, e := range []*edge{&owner, &slug, &parent, &item, &link} {
				e.del, e.upd = "", ""
			}
		}
		t := func(table string) string { return fmt.Sprintf("A%02dV%d%s", g.w, v, table) }
		start := func(table string) { fmt.Fprintf(g.b, "type %s struct {\n", t(table)) }
		end := func(table string) {
			if v == 2 {
				g.b.WriteString("\tLabel *string `orm:\"label,size:60\"`\n")
			}
			name, was := "a_"+strings.ToLower(table)+"s", "b_"+strings.ToLower(table)+"s"
			if v == 2 && table != "Link" {
				name, was = was, name
			}
			fmt.Fprintf(g.b, "}\n\nfunc (%s) TableName() string { return %q }\n\nfunc (%s) PreviousTableNames() []string { return []string{%q} }\n\n", t(table), name, t(table), was)
		}
		soft := func(is bool) {
			if is {
				g.b.WriteString("\tDeletedAt *time.Time `orm:\"deleted_at,softdelete\"`\n")
			}
		}

		start("Owner")
		if composite {
			fmt.Fprintf(g.b, "\tTenantID int64 `orm:\"tenant_id,pk\"`\n\tID %s `orm:\"id,pk%s\"`\n", secondKey, secondOpts)
		} else {
			fmt.Fprintf(g.b, "\tID %s `orm:\"id,pk%s\"`\n", ownerKey, ownerOpts)
		}
		g.b.WriteString("\tSlug string `orm:\"slug,size:40,notnull,uniqueindex::includedeleted\"`\n")
		soft(softOwner)
		if byID {
			g.b.WriteString(g.relation("Items", "[]"+t("Item"), "OwnerID", "", owner, false))
		}
		if bySlug {
			g.b.WriteString(g.relation("SlugItems", "[]"+t("Item"), "OwnerSlug", "Slug", slug, false))
		}
		end("Owner")

		start("Item")
		fmt.Fprintf(g.b, "\tID %s `orm:\"id,pk%s\"`\n", itemKey, itemOpts)
		if byID {
			g.b.WriteString(g.column("OwnerID", "owner_id", ownerKey, owner, ""))
			g.b.WriteString(g.relation("Owner", "*"+t("Owner"), "OwnerID", "", owner, true))
		}
		if bySlug {
			g.b.WriteString(g.column("OwnerSlug", "owner_slug", "string", slug, ""))
			g.b.WriteString(g.relation("OwnerBySlug", "*"+t("Owner"), "OwnerSlug", "Slug", slug, true))
		}
		if tree {
			g.b.WriteString(g.column("ParentID", "parent_id", itemKey, parent, ""))
			g.b.WriteString(g.relation("Parent", "*"+t("Item"), "ParentID", "", parent, true))
			g.b.WriteString(g.relation("Children", "[]"+t("Item"), "ParentID", "", parent, false))
		}
		soft(softItem)
		g.b.WriteString(g.relation("Details", "[]"+t("Detail"), "ItemID", "", item, false))
		const table = "a_links" // in each version
		if links {
			if link.gorm {
				fmt.Fprintf(g.b, "\tTags []%s `gorm:\"many2many:%s;joinForeignKey:ItemID;joinReferences:TagCode%s\"`\n", t("Tag"), table, gormActions(link.del, link.upd))
			} else {
				fmt.Fprintf(g.b, "\tTags []%s `orm:\"m2m:%s,joinfk:item_id,joinref:tag_code%s\"`\n", t("Tag"), table, actionOptions(link.del, link.upd))
			}
		}
		end("Item")

		start("Detail")
		if lines {
			g.b.WriteString(g.column("ItemID", "item_id", itemKey, item, ",pk"))
			g.b.WriteString("\tLine int64 `orm:\"line,pk\"`\n")
		} else {
			g.b.WriteString("\tID int64 `orm:\"id,pk,noauto\"`\n")
			g.b.WriteString(g.column("ItemID", "item_id", itemKey, item, ""))
		}
		g.b.WriteString(g.relation("Item", "*"+t("Item"), "ItemID", "", item, true))
		end("Detail")
		if links {
			start("Tag")
			g.b.WriteString("\tCode string `orm:\"code,pk,size:40\"`\n")
			end("Tag")
			if linkModel {
				start("Link")
				fmt.Fprintf(g.b, "\tItemID %s `orm:\"item_id,pk%s\"`\n\tTagCode string `orm:\"tag_code,pk,size:40\"`\n", itemKey, sized(itemKey))
				end("Link")
			}
		}
		fmt.Fprintf(g.b, "var _ = addActionWorld(%d, %q", g.w, table)
		for _, name := range []string{"Tag", "Owner", "Item", "Detail", "Link"} {
			if name != "Tag" && name != "Link" || links && (name == "Tag" || linkModel) {
				fmt.Fprintf(g.b, ", %s[%s]()", map[bool]string{true: "peopleOf", false: "actingOf"}[v == 0], t(name))
			}
		}
		g.b.WriteString(")\n\n")
	}
}

// actionSource writes the source of action worlds. Of three in a row the second has the action
// RESTRICT, which SQL Server lacks, and the third SET DEFAULT, which MySQL lacks.
func actionSource(seed uint64, count int) ([]byte, error) {
	var b strings.Builder
	b.WriteString("// Code generated by TestWriteActionWorlds; DO NOT EDIT.\n\npackage random_test\n\nimport (\n\t\"time\"\n\n\t\"github.com/google/uuid\"\n)\n\nvar (\n\t_ time.Time\n\t_ uuid.UUID\n)\n\n")
	for w := range count {
		g := actionGen{generator: newGenerator(seed*1000 + uint64(w)), b: &b, w: w, extra: []string{"", "restrict", "set default"}[w%3]}
		g.world()
	}
	return format.Source([]byte(b.String()))
}

// TestWriteActionWorlds writes the models that TestRandomActions goes through anew, from the
// seed LITEORM_RANDOM_ACTION_WORLDS.
func TestWriteActionWorlds(t *testing.T) {
	seed := envInt("LITEORM_RANDOM_ACTION_WORLDS", 0)
	if seed == 0 {
		t.Skip("set LITEORM_RANDOM_ACTION_WORLDS to a seed to write actionworlds_test.go")
	}
	src, err := actionSource(uint64(seed), envInt("LITEORM_RANDOM_WORLD_COUNT", 12))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("actionworlds_test.go", src, 0o644); err != nil {
		t.Fatal(err)
	}
}
