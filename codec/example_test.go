package codec_test

import (
	"fmt"
	"strings"

	"liteorm.org/codec"
)

// tagList stores a []string field as one comma-separated text column.
var tagList = codec.Func(
	func(tags []string) (string, error) { return strings.Join(tags, ","), nil },
	func(s string) ([]string, error) {
		if s == "" {
			return nil, nil
		}
		return strings.Split(s, ","), nil
	},
)

// Func builds a codec from typed encode and decode functions; its stored type,
// string here, picks the column type.
func ExampleFunc() {
	stored, err := tagList.Encode([]string{"go", "sql"})
	if err != nil {
		fmt.Println(err)
		return
	}
	var tags []string
	if err := tagList.Decode(stored, &tags); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%q %q %v\n", stored, tags, codec.StorageKindOf(tagList))
	// Output: "go,sql" ["go" "sql"] text
}

// Register names a codec for the codec: option of an orm tag (and the
// serializer: option of a gorm tag), so both front-ends store the field
// through it.
func ExampleRegister() {
	codec.Register("taglist", tagList)

	type Post struct {
		ID   int64
		Tags []string `orm:"tags,codec:taglist"` // one text column
	}
	_ = Post{Tags: []string{"go", "sql"}}

	c, ok := codec.Get("taglist")
	fmt.Println(ok, codec.StorageKindOf(c))
	// Output: true text
}
