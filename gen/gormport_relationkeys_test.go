package gen

import (
	"strings"
	"testing"
)

// TestPortSourceRelationKeys: a relation field gets the options its port needs to join on
// the columns gorm joins on, and none when it finds them itself.
func TestPortSourceRelationKeys(t *testing.T) {
	const src = `package m

type Country struct {
	Code string ` + "`gorm:\"primaryKey\"`" + `
}

type User struct {
	ID      int64
	Name    string
	Friends []*User   ` + "`gorm:\"many2many:user_friends\"`" + `
	Visited []Country ` + "`gorm:\"many2many:UserVisit\"`" + `
	Planned *[]Country ` + "`gorm:\"many2many:UserPlan\"`" + `
	Rivals  []User    ` + "`gorm:\"many2many:rivals;joinForeignKey:LeftID;joinReferences:RightID\"`" + `
}

type Meta struct {
	EditorID int64
	Editor   *User
	Logs     []Log
}

type Log struct {
	ID         int64
	DocumentID int64
	TicketID   int64
}

type Desk struct {
	ID       int64
	TicketID int64
}

type Ticket struct {
	ID          int64
	UserID      int64
	ApproverID  int64
	User        *User
	Approver    *User
	CountryCode string
	Country     Country
	BuyerName   string
	Buyer       *User ` + "`gorm:\"references:Name\"`" + `
	DeskID      int64
	Desk        *Desk
	Meta        ` + "`gorm:\"embeddedPrefix:meta_\"`" + `
}

type Document struct {
	ID int64
	Meta
	TicketID int64
	Ticket   Ticket
}

// Boss has a boss of their own, a car, and a key of the same name on the car.
type Boss struct {
	ID     int64
	BossID int64
	CarID  int64
	Car    *Car
}

type Car struct {
	ID     int64
	BossID int64
}

// Base is keyed by each model it is part of.
type Base struct {
	Friends []User ` + "`gorm:\"many2many:base_friends\"`" + `
	Visited []Country ` + "`gorm:\"many2many:base_visits\"`" + `
}

type Alpha struct {
	Code string ` + "`gorm:\"primaryKey\"`" + `
	Base
}

type Beta struct {
	ID int64
	Base
}

type Owner struct {
	ID   int64
	Code string
	Toys []Toy ` + "`gorm:\"polymorphicType:Kind;polymorphicId:KindID\"`" + `
	Dolls []Toy ` + "`gorm:\"polymorphic:Owner;foreignKey:Code\"`" + `
}

type Toy struct {
	ID        int64
	Kind      string
	KindID    int64
	OwnerType string
	OwnerID   string
}
`
	for typ, want := range map[string]map[string]string{
		"User": {
			"Friends": `orm:"m2m:user_friends"`,
			"Planned": `orm:"m2m:user_plans,joinref:country_code"`,
			"Visited": `orm:"m2m:user_visits,joinref:country_code"`,
			"Rivals":  `orm:"m2m:rivals,joinfk:left_id,joinref:right_id"`,
		},
		"Ticket": {
			"User": "", "Approver": "",
			"Country": `orm:"fk:country_code"`,
			"Buyer":   `orm:"references:Name,fk:buyer_name"`,
			"Desk":    `orm:"fk:ticket_id"`,
		},
		"Document": {"Ticket": ""},
		"Owner": {
			"Toys":  `orm:"polymorphictype:Kind,polymorphicid:KindID"`,
			"Dolls": `orm:"polymorphic:Owner,references:Code"`,
		},
		"Boss": {"Car": `gorm:"foreignKey:BossID"`},
		"Meta": {"Editor": "", "Logs": ""},
		"Base": {"Friends": `orm:"m2m:base_friends"`, "Visited": `orm:"m2m:base_visits"`},
	} {
		tags, out := portedTags(t, src, typ)
		for field, tag := range want {
			if tags[field] != tag {
				t.Errorf("%s.%s: tag %s, want %s\n%s", typ, field, tags[field], tag, out)
			}
		}
	}
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range notes {
		got = append(got, n.Message)
	}
	all := strings.Join(got, "\n")
	if strings.Contains(all, "Editor:") {
		t.Errorf("a note about Editor, whose key is beside it:\n%s", all)
	}
	for _, want := range []string{
		"Car: gorm reads it as a has-one through Car.BossID; an orm tag would read it as a belongs-to, because Boss has a column boss_id too, so it needs its gorm tag",
		"Friends: gorm joins it on other columns in each struct this one is embedded in, which one tag can't say; declare it in those structs",
	} {
		if strings.Count(all, want) != 1 {
			t.Errorf("no note %q in\n%s", want, all)
		}
	}
}

// TestPortSourceStructColumnOfAcronym: an untagged struct that converts itself is a column
// also in a model whose name has capitals in a row, where a relation would need its key named.
func TestPortSourceStructColumnOfAcronym(t *testing.T) {
	const src = `package m

import "database/sql/driver"

type Money struct{ Cents int64 }

func (m *Money) Scan(src any) error           { return nil }
func (m Money) Value() (driver.Value, error) { return m.Cents, nil }

type Line struct{ ID, HRTeamID int64 }

type HRTeam struct {
	ID     int64
	Budget Money
	Spent  *Money
	Lines  []Line
}
`
	out, _, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\tBudget Money\n", "\tSpent  *Money\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in the port:\n%s", want, out)
		}
	}
}

// TestPortSourceRelationToCompositeKey: a relation through one column to a type with a
// composite key, which gorm joins on the id alone, is named in a note.
func TestPortSourceRelationToCompositeKey(t *testing.T) {
	const src = `package m

type User struct {
	TenantID int64 ` + "`gorm:\"primaryKey\"`" + `
	ID       int64 ` + "`gorm:\"primaryKey\"`" + `
}

type Post struct {
	ID       int64
	AuthorID int64
	Author   *User ` + "`gorm:\"foreignKey:AuthorID\"`" + `
}
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	const want = "Post.Author (User): type User has a composite primary key, of which AuthorID holds a part; name the column to refer to in `references:`"
	for _, n := range notes {
		if n.Message == want {
			return
		}
	}
	t.Errorf("notes %v, want %s", notes, want)
}
