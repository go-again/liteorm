package conformance_test

import (
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type (
	collationOwner struct {
		ID    int64           `orm:"id,pk"`
		Email string          `orm:"email,size:60,unique"`
		Items []collationItem `orm:"fk:owner_id"`
	}
	collationItem struct {
		ID      int64           `orm:"id,pk"`
		OwnerID int64           `orm:"owner_id"`
		Name    string          `orm:"name,size:40,index"`
		Price   int64           `orm:"price,notnull,default:0"`
		Owner   *collationOwner `orm:"fk:owner_id"`
	}
	// collationWider is collationItem with another column.
	collationWider struct {
		ID      int64  `orm:"id,pk"`
		OwnerID int64  `orm:"owner_id"`
		Name    string `orm:"name,size:40,index"`
		Price   int64  `orm:"price,notnull,default:0"`
		Note    string `orm:"note,size:20,notnull,default:'-'"`
	}
)

func (collationOwner) TableName() string { return "Collation_Owners" }
func (collationItem) TableName() string  { return "collation_items" }
func (collationWider) TableName() string { return "collation_items" }

// TestMSSQLCaseSensitiveCollation: in a database whose collation compares names by
// case, or byte by byte, a schema is created, read back and changed as in any other.
func TestMSSQLCaseSensitiveCollation(t *testing.T) {
	for suffix, collation := range map[string]string{"cs": "Latin1_General_100_CS_AS", "bin": "Latin1_General_100_BIN2"} {
		t.Run(collation, func(t *testing.T) {
			ctx := t.Context()
			db := openMSSQLScratch(t, suffix, "COLLATE "+collation, "")
			for range 2 {
				if err := orm.AutoMigrate[collationOwner](ctx, db); err != nil {
					t.Fatal(err)
				}
				if err := orm.AutoMigrate[collationItem](ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			if d, err := orm.Diff[collationItem](ctx, db); err != nil || !d.Empty() {
				t.Fatalf("Diff = %+v, %v; want no difference", d, err)
			}
			cols, err := orm.IntrospectColumnTypes(ctx, db, "collation_items")
			if err != nil || len(cols) != 4 {
				t.Fatalf("IntrospectColumnTypes = %+v, %v; want 4 columns", cols, err)
			}

			owner := collationOwner{Email: "a@example.com", Items: []collationItem{{Name: "One"}, {Name: "one"}}}
			if err := orm.NewRepo[collationOwner](db).CreateWithRelations(ctx, &owner); err != nil {
				t.Fatal(err)
			}
			if n, err := query.Select[collationItem](db).Where("name = ?", "one").Count(ctx); err != nil || n != 1 {
				t.Fatalf("Count of the name one = %d, %v; want 1", n, err)
			}

			if err := orm.AutoMigrate[collationWider](ctx, db); err != nil {
				t.Fatal(err)
			}
			if d, err := orm.Diff[collationWider](ctx, db); err != nil || !d.Empty() {
				t.Fatalf("Diff after the change = %+v, %v; want no difference", d, err)
			}
			got, err := query.Select[collationWider](db).OrderBy(query.RawOrderTerm("id")).All(ctx)
			if err != nil || len(got) != 2 || got[0].Note != "-" || got[0].Name != "One" {
				t.Fatalf("rows after the change = %+v, %v", got, err)
			}
		})
	}
}
