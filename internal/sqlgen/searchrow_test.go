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
		enc   dialect.VectorEncoding
		value any
		want  string
	}{
		{dialect.VectorEncodingFloat32, []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, ?)`},
		{dialect.VectorEncodingInt8, []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, vec_quantize_int8(vec_f32(?), 'unit'))`},
		{dialect.VectorEncodingBit, []float32{1, 0}, `INSERT INTO "v"(rowid, embedding) VALUES (?, vec_quantize_binary(vec_f32(?)))`},
		{dialect.VectorEncodingInt8, []byte{1, 2}, `INSERT INTO "v"(rowid, embedding) VALUES (?, ?)`},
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

// A search option outside its set is an error from every SQL builder, never a
// silent default.
func TestSearchSQLUnknownOption(t *testing.T) {
	prov := SQLite.(dialect.SearchProvisioner)
	syncer := SQLite.(dialect.SearchRowSyncer)
	vector := dialect.SearchSpec{Kind: dialect.SearchVector, Name: "v", Table: "t", Columns: []string{"emb"}, PKColumn: "id", PKType: "int64", Dim: 2}
	fts := dialect.SearchSpec{Kind: dialect.SearchFullText, Name: "f", Table: "t", Columns: []string{"body"}, PKColumn: "id", PKType: "int64"}
	cases := map[string]dialect.SearchSpec{}
	s := vector
	s.Sync = dialect.SearchSync(9)
	cases["vector sync"] = s
	s = vector
	s.Encoding = dialect.VectorEncoding(9)
	cases["vector encoding"] = s
	s = vector
	s.Metric = dialect.VectorMetric(9)
	cases["vector metric"] = s
	s = fts
	s.Detail = dialect.FTSDetail(9)
	cases["fts detail"] = s
	s = fts
	s.Content = dialect.FTSContent(9)
	cases["fts content"] = s
	for name, spec := range cases {
		if stmts, err := prov.ProvisionSearchSQL(spec); err == nil {
			t.Errorf("%s: ProvisionSearchSQL = %q, want an error", name, stmts)
		}
	}
	s = vector
	s.Encoding = dialect.VectorEncoding(9)
	if stmts, err := syncer.UpsertSearchRowSQL(s, int64(1), []float32{1, 0}); err == nil {
		t.Errorf("UpsertSearchRowSQL = %v, want an error", stmts)
	}
}

// Each typed option renders its SQL token; the default detail level writes no
// option.
func TestSearchSQLOptions(t *testing.T) {
	prov := SQLite.(dialect.SearchProvisioner)
	vector := dialect.SearchSpec{Kind: dialect.SearchVector, Name: "v", Table: "t", Columns: []string{"emb"}, PKColumn: "id", PKType: "int64", Dim: 2, Sync: dialect.SearchSyncHooks}
	for _, c := range []struct {
		metric dialect.VectorMetric
		enc    dialect.VectorEncoding
		want   string
	}{
		{dialect.VectorMetricL2, dialect.VectorEncodingFloat32, `CREATE VIRTUAL TABLE IF NOT EXISTS "v" USING vec0(embedding float[2] distance=l2)`},
		{dialect.VectorMetricCosine, dialect.VectorEncodingInt8, `CREATE VIRTUAL TABLE IF NOT EXISTS "v" USING vec0(embedding int8[2] distance=cosine)`},
		{dialect.VectorMetricL1, dialect.VectorEncodingFloat32, `CREATE VIRTUAL TABLE IF NOT EXISTS "v" USING vec0(embedding float[2] distance=l1)`},
		{dialect.VectorMetricHamming, dialect.VectorEncodingBit, `CREATE VIRTUAL TABLE IF NOT EXISTS "v" USING vec0(embedding bit[2])`},
	} {
		s := vector
		s.Metric, s.Encoding = c.metric, c.enc
		stmts, err := prov.ProvisionSearchSQL(s)
		if err != nil {
			t.Fatal(err)
		}
		if len(stmts) != 1 || stmts[0] != c.want {
			t.Errorf("%v/%v:\n got %q\nwant %q", c.metric, c.enc, stmts, c.want)
		}
	}
	fts := dialect.SearchSpec{Kind: dialect.SearchFullText, Name: "f", Table: "t", Columns: []string{"body"}, PKColumn: "id", PKType: "int64"}
	for detail, want := range map[dialect.FTSDetail]string{
		dialect.FTSDetailFull:   `CREATE VIRTUAL TABLE IF NOT EXISTS "f" USING fts5("body", content='t', content_rowid='id')`,
		dialect.FTSDetailColumn: `CREATE VIRTUAL TABLE IF NOT EXISTS "f" USING fts5("body", content='t', content_rowid='id', detail=column)`,
		dialect.FTSDetailNone:   `CREATE VIRTUAL TABLE IF NOT EXISTS "f" USING fts5("body", content='t', content_rowid='id', detail=none)`,
	} {
		s := fts
		s.Detail = detail
		stmts, err := prov.ProvisionSearchSQL(s)
		if err != nil {
			t.Fatal(err)
		}
		if stmts[0] != want {
			t.Errorf("%v:\n got %s\nwant %s", detail, stmts[0], want)
		}
	}
}
