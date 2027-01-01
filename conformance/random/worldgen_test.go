package random_test

import (
	"fmt"
	"go/format"
	"os"
	"strings"
	"testing"
)

// A world is a family of models that refer to one another, in several versions. The types of
// the keys belong to the world, which columns, relations and constraints there are to the
// version.

type worldGen struct {
	*generator
	b     *strings.Builder
	w     int
	names map[string]string // the tables
	owner string            // the type of the key of the owners
	item  string
}

var keyTypes = []string{"int64", "int64", "int64", "int32", "uint32", "uint64", "string", "string", "uuid.UUID", "[]byte"}

// tablesOf are the names that the tables of a world have. The long ones leave the room that
// MySQL needs for the name it gives a foreign key, the table's and _ibfk_1.
var tablesOf = [][]string{
	{"w_owners", "w_items", "w_details", "w_tags", "w_links", "w_notes"},
	{"Order", "group item", "select", "Tag-Names", "w links", "user"},
	{"w_owners_" + strings.Repeat("o", 47), "w_items_" + strings.Repeat("i", 48), "w_details_" + strings.Repeat("d", 46), "w_tags_" + strings.Repeat("t", 49), "w_links_" + strings.Repeat("l", 48), "w_notes_" + strings.Repeat("n", 48)},
}

var worldTables = []string{"Owner", "Item", "Detail", "Tag", "Link", "Note"}

// pointer is the type of a column that refers to a key and can be NULL.
func pointer(typ string) string {
	if typ == "[]byte" {
		return typ
	}
	return "*" + typ
}

// sized is the size option that a key of the type has, which the columns that refer to it repeat.
func sized(typ string) string {
	switch typ {
	case "string":
		return ",size:40"
	case "[]byte":
		return ",size:16"
	}
	return ""
}

// action is what the tag of a relation says about its constraint. null tells whether the
// column can be NULL.
func (g worldGen) action(null bool) string {
	del := []string{"ondelete:cascade", "ondelete:no action", "onupdate:no action", "ondelete:cascade,onupdate:cascade"}
	if null {
		del = append(del, "ondelete:set null", "ondelete:set null")
	}
	switch g.weighted(45, 20, 30, 5) {
	case 1:
		return ",constraint:fk"
	case 2:
		return "," + pickOne(g.generator, del...)
	case 3:
		return ",constraint:-"
	}
	return ""
}

func (g worldGen) field(name, typ, tag string) {
	fmt.Fprintf(g.b, "\t%s %s `orm:\"%s\"`\n", name, typ, tag)
}

// extras are columns that come and go, and change their declaration.
func (g worldGen) extras(table string) {
	for _, c := range []struct {
		name  string
		decls []string
	}{
		{"Qty", []string{"int64|qty", "int64|qty,notnull,default:3", "*int64|qty,check:qty > -5", "int64|qty,index", "int32|qty,default:4,check:qty > -5", "int64|qty,index::desc"}},
		{"Label", []string{"string|label,size:60", "*string|label,size:60,unique", "string|label,size:60,default:'it''s'", "*string|label,size:80,index", "*string|label,size:60,uniqueindex:{t}_label_qty:1", "string|label"}},
		{"Seen", []string{"*time.Time|seen", "*time.Time|seen,index", "sql.NullTime|seen"}},
		{"Kind", []string{"*string|kind,size:20,index:{t}_kind_rank:2", "*string|kind,size:20,check:kind <> 'bad'", "string|kind,size:20,notnull,default:none"}},
		{"Rank", []string{"*int64|rank,index:{t}_kind_rank:1", "*float64|rank", "int64|rank,default:-1"}},
	} {
		if g.chance(45) {
			typ, tag, _ := strings.Cut(pickOne(g.generator, c.decls...), "|")
			g.field(c.name, typ, strings.ReplaceAll(tag, "{t}", fmt.Sprintf("ix%d_%s", g.w, strings.ToLower(table))))
		}
	}
	if g.chance(20) {
		g.field("DeletedAt", "*time.Time", "deleted_at,softdelete")
	}
}

// refers writes a column that refers to the key of target and, mostly, the relation.
func (g worldGen) refers(t func(string) string, name, col, key, target string, required int) {
	typ, null := pointer(key), true
	if g.chance(required) {
		typ, null = key, false
	}
	tag := col + sized(key)
	if !null && g.chance(50) {
		tag += ",notnull"
	}
	if g.chance(30) {
		tag += ",index"
	}
	g.field(name+"ID", typ, tag)
	if g.chance(85) {
		g.field(name, "*"+t(target), "fk:"+col+g.action(null))
	}
}

// keyOf is the type of a key in one version, now and then a wider or narrower one than the
// world's.
func (g worldGen) keyOf(typ string) string {
	if g.chance(90) {
		return typ
	}
	switch typ {
	case "int64":
		return "int32"
	case "int32":
		return "int64"
	case "uint32":
		return "uint64"
	case "uint64":
		return "uint32"
	}
	return typ
}

func (g worldGen) version(v int) {
	t := func(table string) string { return fmt.Sprintf("W%02dV%d%s", g.w, v, table) }
	has := map[string]bool{"Owner": true, "Item": true, "Detail": g.chance(70), "Tag": g.chance(80), "Note": g.chance(60)}
	has["Link"] = has["Tag"] && g.chance(45)
	many := has["Tag"] && g.chance(75)
	owner, item := g.keyOf(g.owner), g.keyOf(g.item)
	samePoly := owner == item
	autokey := func(typ string) string {
		if strings.HasPrefix(typ, "int") || strings.HasPrefix(typ, "uint") {
			return pickOne(g.generator, "", ",noauto")
		}
		return sized(typ)
	}
	slug := g.chance(50)
	links := func(own, other string) string {
		tag := fmt.Sprintf("m2m:%s,joinfk:%s,joinref:%s", g.names["Link"], own, other)
		return tag + pickOne(g.generator, "", "", ",constraint:fk", ",ondelete:cascade")
	}
	for _, table := range worldTables {
		if !has[table] {
			continue
		}
		fmt.Fprintf(g.b, "type %s struct {\n", t(table))
		switch table {
		case "Owner":
			g.field("ID", owner, "id,pk"+autokey(g.owner))
			if slug {
				g.field("Slug", "string", "slug,size:40,notnull,uniqueindex::includedeleted")
			}
			g.extras(table)
			if g.chance(50) {
				g.field("Items", "[]"+t("Item"), "fk:owner_id"+g.action(false))
			}
			if has["Note"] && samePoly && g.chance(60) {
				g.field("Notes", "[]"+t("Note"), "polymorphic:Notable,polymorphicvalue:owner")
			}
		case "Item":
			g.field("ID", item, "id,pk"+autokey(g.item))
			g.refers(t, "Owner", "owner_id", owner, "Owner", 40)
			if g.chance(60) {
				g.refers(t, "Parent", "parent_id", item, "Item", 0)
			}
			if slug && g.chance(70) {
				g.field("OwnerSlug", "*string", "owner_slug,size:40")
				g.field("OwnerBySlug", "*"+t("Owner"), "fk:owner_slug,references:slug"+g.action(true))
			}
			g.extras(table)
			if has["Detail"] && g.chance(50) {
				g.field("Detail", "*"+t("Detail"), "fk:item_id"+g.action(false))
			}
			if many {
				g.field("Tags", "[]"+t("Tag"), links("item_id", "tag_code"))
			}
			if has["Note"] && g.chance(50) {
				g.field("Notes", "[]"+t("Note"), "polymorphic:Notable,polymorphicvalue:item")
			}
		case "Detail":
			g.field("ID", "int64", "id,pk"+pickOne(g.generator, "", ",noauto"))
			g.refers(t, "Item", "item_id", item, "Item", 50)
			g.extras(table)
		case "Tag":
			g.field("Code", "string", "code,pk,size:40")
			g.extras(table)
			if many && g.chance(40) {
				g.field("Items", "[]"+t("Item"), links("tag_code", "item_id"))
			}
		case "Link":
			g.field("ItemID", item, "item_id,pk"+sized(item))
			g.field("TagCode", "string", "tag_code,pk,size:40")
			g.extras(table)
			if g.chance(60) {
				g.field("Item", "*"+t("Item"), "fk:item_id"+g.action(false))
			}
			if g.chance(60) {
				g.field("Tag", "*"+t("Tag"), "fk:tag_code"+g.action(false))
			}
		case "Note":
			g.field("ID", "int64", "id,pk"+pickOne(g.generator, "", ",noauto"))
			g.field("NotableID", pointer(item), "notable_id"+sized(item)+pickOne(g.generator, "", fmt.Sprintf(",index:ix%d_notable:2", g.w)))
			g.field("NotableType", "string", "notable_type,size:20"+pickOne(g.generator, "", fmt.Sprintf(",index:ix%d_notable:1", g.w)))
			g.extras(table)
		}
		g.b.WriteString("}\n\n")
		name := g.names[table]
		if table != "Link" && g.chance(15) { // another name, and back
			other := strings.Replace(name, name[1:3], "xx", 1)
			if g.chance(50) {
				name, other = other, name
			}
			fmt.Fprintf(g.b, "func (%s) TableName() string { return %q }\n\nfunc (%s) PreviousTableNames() []string { return []string{%q} }\n\n", t(table), name, t(table), other)
			continue
		}
		fmt.Fprintf(g.b, "func (%s) TableName() string { return %q }\n\nfunc (%s) PreviousTableNames() []string { return []string{%q} }\n\n", t(table), name, t(table), strings.Replace(name, name[1:3], "xx", 1))
	}
	fmt.Fprintf(g.b, "var _ = addWorld(%d, %d, %q", g.w, v, g.names["Link"])
	for _, table := range worldTables {
		if has[table] {
			fmt.Fprintf(g.b, ", peopleOf[%s]()", t(table))
		}
	}
	g.b.WriteString(")\n\n")
}

// worldSource writes the source of worlds of several versions each.
func worldSource(seed uint64, count, versions int) ([]byte, error) {
	var b strings.Builder
	b.WriteString("// Code generated by TestWriteWorlds; DO NOT EDIT.\n\npackage random_test\n\nimport (\n\t\"database/sql\"\n\t\"time\"\n\n\t\"github.com/google/uuid\"\n)\n\nvar (\n\t_ sql.NullInt64\n\t_ time.Time\n\t_ uuid.UUID\n)\n\n")
	for w := range count {
		g := worldGen{generator: newGenerator(seed*1000 + uint64(w)), b: &b, w: w, names: map[string]string{}}
		g.owner = pickOne(g.generator, keyTypes...)
		g.item = pickOne(g.generator, g.owner, pickOne(g.generator, keyTypes...))
		names := tablesOf[g.weighted(60, 20, 20)]
		for i, t := range worldTables {
			g.names[t] = names[i]
		}
		for v := range versions {
			g.version(v)
		}
	}
	return format.Source([]byte(b.String()))
}

// TestWriteWorlds writes the models that TestRandomWorlds goes through anew, from the seed
// LITEORM_RANDOM_WORLDS.
func TestWriteWorlds(t *testing.T) {
	seed := envInt("LITEORM_RANDOM_WORLDS", 0)
	if seed == 0 {
		t.Skip("set LITEORM_RANDOM_WORLDS to a seed to write worlds_test.go")
	}
	src, err := worldSource(uint64(seed), envInt("LITEORM_RANDOM_WORLD_COUNT", 6), envInt("LITEORM_RANDOM_WORLD_VERSIONS", 5))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("worlds_test.go", src, 0o644); err != nil {
		t.Fatal(err)
	}
}
