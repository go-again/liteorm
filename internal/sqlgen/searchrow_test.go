package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// TestUpsertSearchRowSQL_Encoding: a []float32 embedding bound into an int8 or
// bit vec0 column is quantized in SQL; a float column takes the blob directly,
// and a pre-encoded []byte is bound as given whatever the encoding.
func TestUpsertSearchRowSQL_Encoding(t *testing.T) {
	syncer := SQLite.(dialect.SearchRowSyncer)
	cases := []struct {
		enc   string
		value any
		want  string
	}{
		{"", []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, ?)`},
		{"float32", []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, ?)`},
		{"int8", []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, vec_quantize_int8(vec_f32(?), 'unit'))`},
		{"bit", []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, vec_quantize_binary(vec_f32(?)))`},
		{"int8", []byte{1, 2}, `INSERT INTO "v"(rowid, embedding) VALUES (?, ?)`},
	}
	for _, c := range cases {
		spec := dialect.SearchSpec{Kind: dialect.SearchVector, Name: "v", PKColumn: "id", PKType: "int64", Encoding: c.enc}
		stmts, err := syncer.UpsertSearchRowSQL(spec, int64(1), c.value)
		if err != nil {
			t.Fatalf("%s %T: %v", c.enc, c.value, err)
		}
		if got := stmts[len(stmts)-1].SQL; got != c.want {
			t.Errorf("%s %T:\n got %s\nwant %s", c.enc, c.value, got, c.want)
		}
	}
}
