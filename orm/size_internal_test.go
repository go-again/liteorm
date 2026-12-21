package orm

import (
	"strings"
	"testing"
)

// TestSizeOption: size takes an integer or max, in either tag; anything else is
// an error naming the field and the value.
func TestSizeOption(t *testing.T) {
	for tag, want := range map[string]int{
		`orm:"t,size:40"`:         40,
		`orm:"t,size: 40 "`:       40,
		`orm:"t,size:0"`:          0,
		`gorm:"size:40"`:          40,
		`gorm:"SIZE:40"`:          40,
		`gorm:"size:-1"`:          -1,
		`gorm:"size:max"`:         -1,
		`gorm:"size:MAX"`:         -1,
		`orm:"t,size:max"`:        -1,
		`gorm:"size:40;size:50"`:  50,
		`orm:"t" gorm:"size:abc"`: 0, // the orm tag decides
	} {
		s, err := buildSchema(taggedModel(tag))
		if err != nil {
			t.Errorf("%s: %v", tag, err)
			continue
		}
		if f := s.Fields[1]; f.Size != want || f.dialField.Size != want {
			t.Errorf("%s: Size = %d, want %d", tag, f.Size, want)
		}
	}
	for tag, value := range map[string]string{
		`orm:"t,size:abc"`:  `"abc"`,
		`orm:"t,size:10kb"`: `"10kb"`,
		`orm:"t,size:1.5"`:  `"1.5"`,
		`orm:"t,size"`:      `""`,
		`orm:"t,size:"`:     `""`,
	} {
		_, err := buildSchema(taggedModel(tag))
		if err == nil || !strings.HasPrefix(err.Error(), "orm: ") || !strings.Contains(err.Error(), "field T: size "+value+" is not an integer or max") {
			t.Errorf("%s: err = %v, want an error naming field T and %s", tag, err, value)
		}
	}
}
