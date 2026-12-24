package scan

import (
	"reflect"
	"testing"
)

// TestRelationFromTags: a skip or a codec makes a field no association, a
// relation option makes it one, a column name or a column-only option makes it
// a column, and tags without any of them leave it to the type.
func TestRelationFromTags(t *testing.T) {
	for tag, want := range map[reflect.StructTag]struct{ relation, decided bool }{
		``:                                   {false, false},
		`json:"x"`:                           {false, false},
		`gorm:"-"`:                           {false, true},
		`orm:"-"`:                            {false, true},
		`gorm:"serializer:json"`:             {false, true},
		`orm:"x,codec:json"`:                 {false, true},
		`gorm:"foreignKey:OwnerID"`:          {true, true},
		`orm:"m2m:links"`:                    {true, true},
		`gorm:"column:x"`:                    {false, true},
		`gorm:"type:json"`:                   {false, true},
		`gorm:"not null"`:                    {false, true},
		`gorm:"index"`:                       {false, true},
		`gorm:"column:x;foreignKey:OwnerID"`: {true, true},
		`gorm:"not null;foreignKey:OwnerID"`: {true, true},
		`db:"x"`:                             {false, true},
		`orm:",notnull"`:                     {false, true},
		`gorm:"not null:false"`:              {false, false},
		`gorm:"->"`:                          {false, false},
		`gorm:"-:migration"`:                 {false, false},
		`orm:"x" gorm:"foreignKey:OwnerID"`:  {false, true},
		`gorm:"constraint:OnDelete:CASCADE"`: {true, true},
		`gorm:"serializer:json;foreignKey:Owner"`: {false, true},
	} {
		relation, decided := RelationFromTags(tag)
		if relation != want.relation || decided != want.decided {
			t.Errorf("RelationFromTags(%s) = %v, %v; want %v, %v", tag, relation, decided, want.relation, want.decided)
		}
	}
}
