package orm_test

import (
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

func indexByName(s *orm.Schema, name string) (orm.SearchIndex, bool) {
	for _, ix := range s.SearchIndexes {
		if ix.Name == name {
			return ix, true
		}
	}
	return orm.SearchIndex{}, false
}

// --- tag-declared indexes (dedicated vec:/fts: tags; gosqlite-compatible) ---

type vecTagModel struct {
	ID        int64
	Title     string
	Embedding []float32 `orm:"-" vec:"dim=8;metric=cosine"`
}

func (vecTagModel) TableName() string { return "vec_t" }

func TestSearchTags_Vector(t *testing.T) {
	s, err := orm.SchemaOf[vecTagModel]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 1 {
		t.Fatalf("want 1 index, got %d", len(s.SearchIndexes))
	}
	ix := s.SearchIndexes[0]
	if ix.Kind != dialect.SearchVector {
		t.Errorf("kind = %v, want SearchVector", ix.Kind)
	}
	if ix.Name != "vec_t_vec" {
		t.Errorf("name = %q, want vec_t_vec", ix.Name)
	}
	if len(ix.Fields) != 1 || ix.Fields[0] != "Embedding" {
		t.Errorf("fields = %v, want [Embedding]", ix.Fields)
	}
	if ix.Dim != 8 {
		t.Errorf("dim = %d, want 8", ix.Dim)
	}
	if ix.Metric != orm.Cosine {
		t.Errorf("metric = %v, want Cosine", ix.Metric)
	}
}

// gosqlite used the `fts5:` tag with `+`-joined tokenizers; liteorm accepts that
// form unchanged so a model ports across.
type fts5AliasModel struct {
	ID   int64
	Body string `fts5:"tokenize=porter+unicode61"`
}

func (fts5AliasModel) TableName() string { return "fts5_alias" }

func TestSearchTags_FTS5Alias(t *testing.T) {
	s, err := orm.SchemaOf[fts5AliasModel]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 1 || s.SearchIndexes[0].Kind != dialect.SearchFullText {
		t.Fatalf("want 1 full-text index, got %v", s.SearchIndexes)
	}
	if got := s.SearchIndexes[0].Tokenizer; got != "porter unicode61" {
		t.Errorf("tokenizer = %q, want %q (the + should normalize to a space)", got, "porter unicode61")
	}
}

type ftsTagModel struct {
	ID   int64
	Body string `fts:"tokenize=porter unicode61;prefix=2 3 4"`
}

func (ftsTagModel) TableName() string { return "fts_tag" }

func TestSearchTags_FullText(t *testing.T) {
	s, err := orm.SchemaOf[ftsTagModel]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 1 {
		t.Fatalf("want 1 index, got %d", len(s.SearchIndexes))
	}
	ix := s.SearchIndexes[0]
	if ix.Kind != dialect.SearchFullText || ix.Name != "fts_tag_fts" {
		t.Errorf("got kind=%v name=%q", ix.Kind, ix.Name)
	}
	if ix.Tokenizer != "porter unicode61" {
		t.Errorf("tokenizer = %q, want %q", ix.Tokenizer, "porter unicode61")
	}
	if want := []int{2, 3, 4}; !slices.Equal(ix.Prefix, want) {
		t.Errorf("prefix = %v, want %v", ix.Prefix, want)
	}
}

func TestSearchTags_VectorMetricDefaultsCosine(t *testing.T) {
	type m struct {
		ID  int64
		Emb []float32 `orm:"-" vec:"dim=4"`
	}
	s, err := orm.SchemaOf[m]()
	if err != nil {
		t.Fatal(err)
	}
	if s.SearchIndexes[0].Metric != orm.Cosine {
		t.Errorf("default metric = %v, want Cosine", s.SearchIndexes[0].Metric)
	}
}

// --- method-declared indexes (full power: multi-field FTS, weights, sync) ---

type methodModel struct {
	ID        int64
	Title     string
	Body      string
	Embedding []float32 `orm:"-"` // sidecar-only; not a base column
}

func (methodModel) TableName() string { return "mm" }

func (methodModel) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title", "Body").WithTokenizer("porter unicode61").WithWeights(2, 1),
		orm.VectorIndex("Embedding", 8).WithMetric(orm.Cosine).WithSync(orm.SyncHooks),
	}
}

func TestSearchMethod(t *testing.T) {
	s, err := orm.SchemaOf[methodModel]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 2 {
		t.Fatalf("want 2 indexes, got %d", len(s.SearchIndexes))
	}
	fts, ok := indexByName(s, "mm_fts")
	if !ok {
		t.Fatal("missing mm_fts")
	}
	if !slices.Equal(fts.Fields, []string{"Title", "Body"}) {
		t.Errorf("fts fields = %v", fts.Fields)
	}
	if !slices.Equal(fts.Weights, []float64{2, 1}) {
		t.Errorf("fts weights = %v", fts.Weights)
	}
	vec, ok := indexByName(s, "mm_vec")
	if !ok {
		t.Fatal("missing mm_vec")
	}
	if vec.Sync != orm.SyncHooks {
		t.Errorf("vec sync = %v, want SyncHooks", vec.Sync)
	}
}

// --- merge: method wins on a sidecar-name collision ---

type mergeModel struct {
	ID        int64
	Body      string    `fts:""`
	Embedding []float32 `orm:"-" vec:"dim=4"` // default name mm2_vec, dim 4
}

func (mergeModel) TableName() string { return "mm2" }

func (mergeModel) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 16).WithName("mm2_vec")} // overrides the tag's dim 4
}

func TestSearchMerge_MethodWins(t *testing.T) {
	s, err := orm.SchemaOf[mergeModel]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 2 {
		t.Fatalf("want 2 indexes (fts from tag + vec from method), got %d", len(s.SearchIndexes))
	}
	if _, ok := indexByName(s, "mm2_fts"); !ok {
		t.Error("tag-declared mm2_fts should survive the merge")
	}
	vec, ok := indexByName(s, "mm2_vec")
	if !ok {
		t.Fatal("missing mm2_vec")
	}
	if vec.Dim != 16 {
		t.Errorf("dim = %d, want 16 (method should win over the tag's 4)", vec.Dim)
	}
}

// --- two method-declared indexes resolving to one sidecar name ---

type methodCollide struct {
	ID    int64
	Title string
	Body  string
}

func (methodCollide) TableName() string { return "mc" }

func (methodCollide) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title"), orm.FullTextIndex("Body")}
}

type methodCollideNamed struct {
	ID    int64
	Title string
	Body  string
}

func (methodCollideNamed) TableName() string { return "mcn" }

func (methodCollideNamed) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title"), orm.FullTextIndex("Body").WithName("mcn_body_fts")}
}

// methodCollideTag declares a tag index and two method indexes sharing its
// name: the method may replace the tag's index, but not twice.
type methodCollideTag struct {
	ID    int64
	Title string `fts:""`
	Body  string
}

func (methodCollideTag) TableName() string { return "mct" }

func (methodCollideTag) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title", "Body"), orm.FullTextIndex("Body").WithName("mct_fts")}
}

func TestSearchMethodNameCollision(t *testing.T) {
	_, err := orm.SchemaOf[methodCollide]()
	if err == nil {
		t.Fatal("two method indexes named mc_fts: want an error")
	}
	for _, want := range []string{"mc_fts", "[Title]", "[Body]", "WithName"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if _, err := orm.SchemaOf[methodCollideTag](); err == nil || !strings.Contains(err.Error(), "mct_fts") {
		t.Errorf("methodCollideTag: err = %v, want a collision on mct_fts", err)
	}
	s, err := orm.SchemaOf[methodCollideNamed]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.SearchIndexes) != 2 {
		t.Fatalf("want 2 indexes, got %d", len(s.SearchIndexes))
	}
	for _, name := range []string{"mcn_fts", "mcn_body_fts"} {
		if _, ok := indexByName(s, name); !ok {
			t.Errorf("missing %s", name)
		}
	}
}

func TestSearch_NoIndexes(t *testing.T) {
	type plain struct {
		ID   int64
		Name string
	}
	s, err := orm.SchemaOf[plain]()
	if err != nil {
		t.Fatal(err)
	}
	if s.SearchIndexes != nil {
		t.Errorf("want nil SearchIndexes, got %v", s.SearchIndexes)
	}
}

// --- validation failures ---

func TestSearchValidation(t *testing.T) {
	t.Run("missing dim", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:""`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "dim")
	})
	t.Run("unknown metric", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:"dim=4;metric=bogus"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "metric")
	})
	t.Run("vec and fts on one field", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:"dim=4" fts:""`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "both")
	})
	t.Run("two unnamed fts tags collide", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:""`
			Body  string `fts:""`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "explicit name")
	})
}

type badFieldModel struct {
	ID   int64
	Body string
}

func (badFieldModel) TableName() string { return "bad_field" }
func (badFieldModel) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Nope")}
}

type badWeightsModel struct {
	ID    int64
	Title string
	Body  string
}

func (badWeightsModel) TableName() string { return "bad_weights" }
func (badWeightsModel) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title", "Body").WithWeights(1, 2, 3)}
}

type badVecFieldsModel struct {
	ID int64
	A  []float32 `orm:"-"`
	B  []float32 `orm:"-"`
}

func (badVecFieldsModel) TableName() string { return "bad_vec" }
func (badVecFieldsModel) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{{Kind: dialect.SearchVector, Fields: []string{"A", "B"}, Dim: 4}}
}

type strPKFullText struct {
	Code  string `orm:"code,pk"`
	Title string `fts:""`
}

func (strPKFullText) TableName() string { return "str_pk_fts" }

func TestSearch_FullTextRequiresInt64PK(t *testing.T) {
	// A string-PK model with full-text must fail when its spec is resolved (at
	// AutoMigrate), not silently provision a sidecar that breaks on first write.
	_, err := orm.SearchSpecs[strPKFullText]()
	if err == nil {
		t.Fatal("want an error for string-PK full-text, got nil")
	}
	if !strings.Contains(err.Error(), "integer primary key") {
		t.Errorf("error %q should explain the integer-PK requirement", err.Error())
	}
}

func TestSearchMethodValidation(t *testing.T) {
	mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[badFieldModel]() }, "unknown field")
	mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[badWeightsModel]() }, "weights")
	mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[badVecFieldsModel]() }, "exactly one field")
}

// --- helpers ---

func mustSchemaErr(t *testing.T, fetch func() (*orm.Schema, error), want string) {
	t.Helper()
	_, err := fetch()
	if err == nil {
		t.Fatalf("want error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

// --- tag keys ---

// An unknown vec:/fts: key is an error naming the field and the key, never a
// silently ignored option.
func TestSearchTagUnknownKey(t *testing.T) {
	t.Run("vec", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:"dim=3;metrik=l1"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `field "Emb": unknown vec tag key "metrik"`)
	})
	t.Run("vec takes no full-text key", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:"dim=3;tokenize=porter"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `unknown vec tag key "tokenize"`)
	})
	t.Run("fts", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:"tokenizer=porter"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `field "Title": unknown fts tag key "tokenizer"`)
	})
	t.Run("fts takes no vector key", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts5:"dim=3"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `unknown fts tag key "dim"`)
	})
}

type vecAllKeys struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=4;metric=l1;encoding=int8;table=emb_idx;sync=hooks"`
}

func (vecAllKeys) TableName() string { return "vec_all_keys" }

type ftsAllKeys struct {
	ID    int64
	Title string `fts:"tokenize=porter+unicode61;detail=column;prefix=2,3;weights=2;table=title_idx;sync=triggers;external=true;contentless=false"`
}

func (ftsAllKeys) TableName() string { return "fts_all_keys" }

// Every documented key is accepted.
func TestSearchTagKnownKeys(t *testing.T) {
	s, err := orm.SchemaOf[vecAllKeys]()
	if err != nil {
		t.Fatal(err)
	}
	v := s.SearchIndexes[0]
	if v.Dim != 4 || v.Metric != orm.L1 || v.Encoding != orm.VectorEncodingInt8 || v.Name != "emb_idx" || v.Sync != orm.SyncHooks {
		t.Errorf("vec index = %+v", v)
	}
	s, err = orm.SchemaOf[ftsAllKeys]()
	if err != nil {
		t.Fatal(err)
	}
	f := s.SearchIndexes[0]
	if f.Tokenizer != "porter unicode61" || f.Detail != orm.FTSDetailColumn || !slices.Equal(f.Prefix, []int{2, 3}) ||
		!slices.Equal(f.Weights, []float64{2}) || f.Name != "title_idx" || f.Sync != orm.SyncTriggers || f.Content != orm.FTSContentExternal {
		t.Errorf("fts index = %+v", f)
	}
}

// The content modes a full-text index can't use are an error, not ignored.
func TestSearchTagUnsupportedContentMode(t *testing.T) {
	t.Run("external=false", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:"external=false"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "external content")
	})
	t.Run("contentless", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:"contentless=true"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, "external content")
	})
}

// --- sync mode ---

type ftsHooksMethod struct {
	ID    int64
	Title string
	Body  string
}

func (ftsHooksMethod) TableName() string { return "fts_hooks_method" }
func (ftsHooksMethod) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title", "Body").WithSync(orm.SyncHooks)}
}

// A full-text index is kept in sync by triggers only: hook sync, by tag or by
// WithSync, is an error naming the field rather than silently ignored.
func TestSearchFullTextHookSyncRejected(t *testing.T) {
	t.Run("tag", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:"sync=hooks"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `full-text index on "m" field Title`)
	})
	t.Run("WithSync", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[ftsHooksMethod]() }, "Title, Body")
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[ftsHooksMethod]() }, "hook sync")
	})
	t.Run("vector hook sync still works", func(t *testing.T) {
		specs, err := orm.SearchSpecs[vecAllKeys]()
		if err != nil {
			t.Fatal(err)
		}
		if specs[0].Sync != dialect.SearchSyncHooks {
			t.Errorf("vector sync = %v, want hooks", specs[0].Sync)
		}
	})
}

type ftsContentlessMethod struct {
	ID    int64
	Title string
}

func (ftsContentlessMethod) TableName() string { return "fts_contentless_method" }
func (ftsContentlessMethod) SearchIndexes() []orm.SearchIndex {
	ix := orm.FullTextIndex("Title")
	ix.Content = orm.FTSContentless
	return []orm.SearchIndex{ix}
}

func TestSearchMethodUnsupportedContentMode(t *testing.T) {
	mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[ftsContentlessMethod]() }, `content mode "contentless"`)
}

// --- dialect option conversion ---

type vecBadMetric struct {
	ID  int64
	Emb []float32 `orm:"-"`
}

func (vecBadMetric) TableName() string { return "vec_bad_metric" }
func (vecBadMetric) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Emb", 4).WithMetric(orm.Metric(9))}
}

type ftsBadDetail struct {
	ID    int64
	Title string
}

func (ftsBadDetail) TableName() string { return "fts_bad_detail" }
func (ftsBadDetail) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.FullTextIndex("Title").WithDetail(orm.FTSDetail(9))}
}

type ftsBadContent struct {
	ID    int64
	Title string
}

func (ftsBadContent) TableName() string { return "fts_bad_content" }
func (ftsBadContent) SearchIndexes() []orm.SearchIndex {
	ix := orm.FullTextIndex("Title")
	ix.Content = orm.FTSContent(9)
	return []orm.SearchIndex{ix}
}

type vecBadEncoding struct {
	ID  int64
	Emb []float32 `orm:"-"`
}

func (vecBadEncoding) TableName() string { return "vec_bad_encoding" }
func (vecBadEncoding) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Emb", 4).WithEncoding(orm.VectorEncoding(9))}
}

type vecBadSync struct {
	ID  int64
	Emb []float32 `orm:"-"`
}

func (vecBadSync) TableName() string { return "vec_bad_sync" }
func (vecBadSync) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Emb", 4).WithSync(orm.SyncMode(9))}
}

type vecBadKind struct {
	ID  int64
	Emb []float32 `orm:"-"`
}

func (vecBadKind) TableName() string { return "vec_bad_kind" }
func (vecBadKind) SearchIndexes() []orm.SearchIndex {
	ix := orm.VectorIndex("Emb", 4)
	ix.Kind = 9
	return []orm.SearchIndex{ix}
}

// An option value outside its set is a schema error, by tag or by method.
func TestSearchUnknownOptionValues(t *testing.T) {
	t.Run("encoding tag", func(t *testing.T) {
		type m struct {
			ID  int64
			Emb []float32 `orm:"-" vec:"dim=4;encoding=int16"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `unknown vector encoding "int16"`)
	})
	t.Run("detail tag", func(t *testing.T) {
		type m struct {
			ID    int64
			Title string `fts:"detail=partial"`
		}
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[m]() }, `unknown full-text detail "partial"`)
	})
	t.Run("metric method", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[vecBadMetric]() }, `unknown vector metric "VectorMetric(9)"`)
	})
	t.Run("detail method", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[ftsBadDetail]() }, `unknown full-text detail "FTSDetail(9)"`)
	})
	t.Run("encoding method", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[vecBadEncoding]() }, `unknown vector encoding "VectorEncoding(9)"`)
	})
	t.Run("content method", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[ftsBadContent]() }, `content mode "FTSContent(9)"`)
	})
	t.Run("sync method", func(t *testing.T) {
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[vecBadSync]() }, "unknown sync mode SyncMode(9)")
		mustSchemaErr(t, func() (*orm.Schema, error) { return orm.SchemaOf[vecBadKind]() }, "unknown kind SearchKind(9)")
	})
}

// Tag values reach the dialect spec as the matching typed options.
func TestSearchSpecTypedOptions(t *testing.T) {
	specs, err := orm.SearchSpecs[vecAllKeys]()
	if err != nil {
		t.Fatal(err)
	}
	if v := specs[0]; v.Metric != dialect.VectorMetricL1 || v.Encoding != dialect.VectorEncodingInt8 || v.Sync != dialect.SearchSyncHooks {
		t.Errorf("vector spec = %v %v %v", v.Metric, v.Encoding, v.Sync)
	}
	specs, err = orm.SearchSpecs[ftsAllKeys]()
	if err != nil {
		t.Fatal(err)
	}
	if f := specs[0]; f.Detail != dialect.FTSDetailColumn || f.Content != dialect.FTSContentExternal || f.Sync != dialect.SearchSyncTriggers {
		t.Errorf("full-text spec = %v %v %v", f.Detail, f.Content, f.Sync)
	}
}

// Every orm.Metric renders the dialect token, and an unknown one says so.
func TestMetricString(t *testing.T) {
	for m, want := range map[orm.Metric]string{orm.L2: "l2", orm.Cosine: "cosine", orm.L1: "l1", orm.Hamming: "hamming", orm.Metric(9): "VectorMetric(9)"} {
		if got := m.String(); got != want {
			t.Errorf("Metric(%d).String() = %q, want %q", int(m), got, want)
		}
	}
}

type typedOptsMethod struct {
	ID    int64
	Title string
	Emb   []float32 `orm:"-"`
}

func (typedOptsMethod) TableName() string { return "typed_opts_method" }
func (typedOptsMethod) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title").WithDetail(orm.FTSDetailNone),
		orm.VectorIndex("Emb", 8).WithMetric(orm.Hamming).WithEncoding(orm.VectorEncodingBit),
	}
}

// The orm option types are the dialect types.
var (
	_ dialect.VectorMetric   = orm.Hamming
	_ dialect.VectorEncoding = orm.VectorEncodingBit
	_ dialect.FTSDetail      = orm.FTSDetailNone
	_ dialect.FTSContent     = orm.FTSContentExternal
)

// The typed options set by the With* methods reach the dialect spec unchanged.
func TestSearchMethodTypedOptions(t *testing.T) {
	specs, err := orm.SearchSpecs[typedOptsMethod]()
	if err != nil {
		t.Fatal(err)
	}
	if f := specs[0]; f.Detail != dialect.FTSDetailNone || f.Content != dialect.FTSContentExternal {
		t.Errorf("full-text spec = %v %v", f.Detail, f.Content)
	}
	if v := specs[1]; v.Metric != dialect.VectorMetricHamming || v.Encoding != dialect.VectorEncodingBit {
		t.Errorf("vector spec = %v %v", v.Metric, v.Encoding)
	}
}

type compositePKSearch struct {
	TenantID int64  `orm:"tenant_id,pk"`
	DocID    int64  `orm:"doc_id,pk"`
	Title    string `fts:""`
}

func (compositePKSearch) TableName() string { return "composite_pk_search" }

// A search index is keyed by a single-column primary key; a composite key is
// reported with the shared single-key error naming the index and the type.
func TestSearchSpecCompositePK(t *testing.T) {
	_, err := orm.SearchSpecs[compositePKSearch]()
	if err == nil {
		t.Fatal("want an error for a search index on a composite-key model")
	}
	for _, want := range []string{`search index "composite_pk_search_fts"`, "composite primary key; a single-column one is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}
