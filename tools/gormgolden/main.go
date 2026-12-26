// Command gormgolden writes the golden naming data that liteorm's GormNaming
// strategy is tested against: the column, table, join table, index and foreign key names
// of GORM's default schema.NamingStrategy for a broad list of Go identifiers, and the
// singulars GORM names the join keys of a many-to-many relation after.
//
// It is a separate module so the liteorm modules never depend on GORM. It is
// not part of the repository's go.work; run it from this directory with:
//
//	GOWORK=off go run .
//
// The output path defaults to ../../internal/scan/testdata/gorm_naming.json.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strings"

	"github.com/jinzhu/inflection"
	"gorm.io/gorm/schema"
)

// initialisms is GORM's common-initialism list, in GORM's order. Every entry is
// exercised alone, as a prefix, as a suffix and next to every other entry.
var initialisms = []string{
	"API", "ASCII", "CPU", "CSS", "DNS", "EOF", "GUID", "HTML", "HTTP", "HTTPS",
	"ID", "IP", "JSON", "LHS", "QPS", "RAM", "RHS", "RPC", "SLA", "SMTP", "SSH",
	"TLS", "TTL", "UID", "UI", "UUID", "URI", "URL", "UTF8", "VM", "XML", "XSRF",
	"XSS",
}

// base are identifiers covering acronym runs, digits, underscores and common
// model field names.
var base = []string{
	"TLSMode", "LBPolicy", "APIKey", "HTTPSPort", "HAProxyHTTPSRule", "ID", "UserID",
	"URL", "OAuth2Token", "X509Cert", "IPv6Addr", "ChatMsg", "ALBSnippet", "ALBSnippetID",
	"CreatedAt", "UpdatedAt", "DeletedAt", "Name", "A", "B", "AB", "Ab", "aB", "ab",
	"P1", "P2", "Item2", "User2ID", "V2API", "Base64Data", "SHA256Sum", "MD5", "UTF8Name",
	"JSONData", "XMLHTTPRequest", "HTTPServer", "ServeHTTP", "GetURLs", "URLs", "IDs",
	"UserIDs", "PDFFile", "DBName", "SQLQuery", "OSName", "IOReader", "AWSRegion",
	"S3Bucket", "EC2Instance", "K8sNode", "My_Field", "my_field", "Snake_Case_Name",
	"A_B", "_Leading", "Trailing_", "ABC_DEF", "FooBAR", "FooBARBaz", "FOO", "FOOBar",
	"lowercase", "camelCase", "HTML5Doc", "ISBN13", "Ipv4", "IPV4", "TCPAddr",
	"UDPConn", "SMTPServer", "SSHKey", "TTLSeconds", "UIDNumber", "UUIDv4", "VMState",
	"XSRFToken", "XSSFilter", "CPUCount", "RAMSize", "QPSLimit", "SLATarget", "RPCPort",
	"LHSValue", "RHSValue", "EOFMarker", "DNSName", "CSSClass", "ASCIIArt", "GUIDValue",
	"HTTPSURL", "APIURL", "URLID", "IDURL", "UserAPIKeyID", "HTTPAPIJSONXML",
}

// plurals exercise GORM's pluralizer: irregulars, uncountables and every suffix
// rule, alone and inside compound names.
var plurals = []string{
	"Person", "Child", "Status", "Data", "Equipment", "Information", "Address",
	"Category", "Quiz", "Index", "Matrix", "Analysis", "Series", "Man", "Woman",
	"Human", "SalesPerson", "Sex", "Move", "Mombie", "Octopus", "Virus", "Octopi",
	"Alias", "Bus", "Buffalo", "Tomato", "Medium", "Datum", "Stadium", "Knife", "Wife",
	"Wolf", "Half", "Leaf", "Roof", "Safe", "Hive", "Archive", "Day", "Key", "Toy",
	"Fly", "Query", "Soliloquy", "Box", "Church", "Dish", "Kiss", "Mouse", "Louse",
	"Mice", "Ox", "Oxen", "Axis", "Testis", "Crisis", "Basis", "Vertex", "Money",
	"Rice", "Fish", "Sheep", "Jeans", "Police", "Species", "News", "UserEquipment",
	"UserStatus", "BlogPost", "UserProfile", "Photo", "Hero", "Echo", "Gas", "Glass",
	"Item2", "Users", "Children", "People", "Cactus", "Campus", "Process", "Access",
	"Database", "Movie", "Cookie", "Shoe", "Fox", "Quy", "Y", "S", "F", "Fe", "FFe",
	"Elf", "Self", "Dwarf", "Scarf", "Staff", "Chief", "Belief", "Life", "Giraffe",
	"Taxi", "Menu", "Zoo", "Radio", "Video", "Studio", "Tattoo", "Potato", "Halo",
	"SMS", "GPS", "OS", "Ups", "IPAddress", "APIStatus", "HTTPSProxy",
}

type name struct {
	In        string `json:"in"`
	Column    string `json:"column"`
	Table     string `json:"table"`
	JoinTable string `json:"join_table"`
	Singular  string `json:"singular"`
}

type index struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Limit  int    `json:"limit"`
	Name   string `json:"name"`
}

type foreignKey struct {
	Table    string `json:"table"`
	Relation string `json:"relation"`
	Limit    int    `json:"limit"`
	Name     string `json:"name"`
}

type golden struct {
	GormVersion string       `json:"gorm_version"`
	Names       []name       `json:"names"`
	Indexes     []index      `json:"indexes"`
	ForeignKeys []foreignKey `json:"foreign_keys"`
}

func main() {
	out := flag.String("o", "../../internal/scan/testdata/gorm_naming.json", "output path")
	flag.Parse()

	ns := schema.NamingStrategy{}
	g := golden{GormVersion: gormVersion()}

	seen := map[string]bool{}
	for _, in := range inputs() {
		if seen[in] {
			continue
		}
		seen[in] = true
		g.Names = append(g.Names, name{
			In: in, Column: ns.ColumnName("", in), Table: ns.TableName(in),
			JoinTable: ns.JoinTableName(in), Singular: inflection.Singular(in),
		})
	}

	long := "VeryLongFieldNameThatPushesTheGeneratedIndexNamePastTheLimit"
	idx := [][2]string{
		{"alb_snippets", "Host"},
		{"alb_snippets", "DeletedAt"},
		{"alb_snippets", "TLSMode"},
		{"ha_proxy_http_s_rules", "APIKey"},
		{"ha_proxy_http_s_rules", "ALBSnippetID"},
		{"users", "Email"},
		{"a", strings.Repeat("X", 56)},
		{"a", strings.Repeat("X", 57)},
		{"a", strings.Repeat("X", 58)},
		{"a", strings.Repeat("X", 59)},
		{"ha_proxy_http_s_rules", long},
		{"ha_proxy_http_s_rules", "HAProxyHTTPSRuleBackendServerTLSCertificateID"},
		{"customer_subscription_billing_events", "PaymentProviderTransactionReference"},
		{"t.schema", "Col"},
		{"very_long_table_name_for_the_index_truncation_rule", "SomeColumn"},
		{strings.Repeat("t", 64), "ID"},
	}

	// 63 is the limit that GORM's Postgres driver sets, 64 its default.
	for _, limit := range []int{64, 63} {
		ns := schema.NamingStrategy{IdentifierMaxLength: limit}
		for _, p := range idx {
			g.Indexes = append(g.Indexes, index{Table: p[0], Column: p[1], Limit: limit, Name: ns.IndexName(p[0], p[1])})
		}
		for _, p := range [][2]string{
			{"orders", "Customer"},
			{"orders", "TLSOwner"},
			{"ha_proxy_http_s_rules", "ALBSnippet"},
			{"t.schema", "Owner"},
			{"a", strings.Repeat("X", 57)},
			{"a", strings.Repeat("X", 58)},
			{"a", strings.Repeat("X", 59)},
			{"a", strings.Repeat("X", 60)},
			{"customer_subscription_billing_events", "PaymentProviderTransactionReference"},
			{strings.Repeat("t", 64), "Owner"},
		} {
			g.ForeignKeys = append(g.ForeignKeys, foreignKey{Table: p[0], Relation: p[1], Limit: limit,
				Name: ns.RelationshipFKName(schema.Relationship{Name: p[1], Schema: &schema.Schema{Table: p[0]}})})
		}
	}

	if err := os.WriteFile(*out, encode(g), 0o644); err != nil {
		fail(fmt.Errorf("gormgolden: %w", err))
	}
	fmt.Printf("wrote %d names, %d index names and %d foreign key names to %s\n", len(g.Names), len(g.Indexes), len(g.ForeignKeys), *out)
}

// inputs is the full identifier list: the base names, the plurals and their plurals, and every
// initialism alone, as a prefix, as a suffix, mid-word and next to every other
// initialism.
func inputs() []string {
	in := append(append([]string{}, base...), plurals...)
	for _, p := range plurals {
		in = append(in, inflection.Plural(p))
	}
	for _, a := range initialisms {
		in = append(in, a, a+"Name", "User"+a, "My"+a+"Value", a+"2", a+"s", a+"_"+"Field")
		for _, b := range initialisms {
			in = append(in, a+b)
		}
	}
	return in
}

// encode renders g as JSON with one name or index entry per line, so a change
// in GORM's output shows up as a readable diff.
func encode(g golden) []byte {
	var b strings.Builder
	line := func(v any) string {
		j, err := json.Marshal(v)
		if err != nil {
			fail(fmt.Errorf("gormgolden: encode: %w", err))
		}
		return string(j)
	}
	b.WriteString("{\n  \"gorm_version\": " + line(g.GormVersion) + ",\n  \"names\": [\n")
	for i, n := range g.Names {
		b.WriteString("    " + line(n))
		if i < len(g.Names)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("  ],\n  \"indexes\": [\n")
	for i, x := range g.Indexes {
		b.WriteString("    " + line(x))
		if i < len(g.Indexes)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("  ],\n  \"foreign_keys\": [\n")
	for i, x := range g.ForeignKeys {
		b.WriteString("    " + line(x))
		if i < len(g.ForeignKeys)-1 {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
	}
	b.WriteString("  ]\n}\n")
	return []byte(b.String())
}

func gormVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		fail(errors.New("gormgolden: no build info"))
	}
	for _, d := range bi.Deps {
		if d.Path == "gorm.io/gorm" {
			if d.Replace != nil {
				return d.Replace.Version
			}
			return d.Version
		}
	}
	fail(errors.New("gormgolden: gorm.io/gorm not found in build info"))
	return ""
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
