package orm

import (
	"reflect"
	"strings"
	"testing"
)

// TestFeatureTagKeysAnyCase: the lob, vec and fts option keys match in any
// letter case and with surrounding space.
func TestFeatureTagKeysAnyCase(t *testing.T) {
	lf, err := lobOptions(reflect.StructField{Name: "Blob", Type: lobType, Tag: `lob:" CHUNK=64k ; Compress=best ; DeDup "`})
	if err != nil || lf.ChunkSize != 64<<10 || lf.Compression != CompressionBest || !lf.Dedup {
		t.Errorf("lob = %+v, %v", lf, err)
	}
	ix, ok, err := parseVecTag("Emb", " DIM=4 ; Metric=l1 ; ENCODING=int8 ; Table=v ; SYNC=hooks ", "t")
	if err != nil || !ok || ix.Dim != 4 || ix.Metric != L1 || ix.Encoding != VectorEncodingInt8 || ix.Name != "v" || ix.Sync != SyncHooks {
		t.Errorf("vec = %+v, %v, %v", ix, ok, err)
	}
	ix, ok, err = parseFTSTag("Title", "TOKENIZE=porter;Detail=none;PREFIX=2;Weights=3;TABLE=f;Sync=triggers;EXTERNAL=true;Contentless=false", "t")
	if err != nil || !ok || ix.Tokenizer != "porter" || ix.Detail != FTSDetailNone || len(ix.Prefix) != 1 || len(ix.Weights) != 1 ||
		ix.Name != "f" || ix.Sync != SyncTriggers || ix.Content != FTSContentExternal {
		t.Errorf("fts = %+v, %v, %v", ix, ok, err)
	}
}

// TestFeatureTagUnknownKeyErrors: an unknown option key is an error naming the
// field, the key as written (lob) or lower-cased (vec, fts), and the keys the
// tag accepts.
func TestFeatureTagUnknownKeyErrors(t *testing.T) {
	_, err := lobOptions(reflect.StructField{Name: "Blob", Type: lobType, Tag: `lob:"chunk=1k;Shrink=on"`})
	if want := `orm: LOB field "Blob": unknown lob option "Shrink"`; err == nil || err.Error() != want {
		t.Errorf("lob err = %v, want %s", err, want)
	}
	_, _, err = parseVecTag("Emb", "dim=3;Metrik=l1", "t")
	if want := `orm: field "Emb": unknown vec tag key "metrik" (want one of dim, metric, encoding, table, sync)`; err == nil || err.Error() != want {
		t.Errorf("vec err = %v, want %s", err, want)
	}
	_, _, err = parseFTSTag("Title", "Dim=3", "t")
	if want := `orm: field "Title": unknown fts tag key "dim" (want one of tokenize, detail, prefix, weights, table, sync, external, contentless)`; err == nil || err.Error() != want {
		t.Errorf("fts err = %v, want %s", err, want)
	}
	_, _, err = parseFTSTag("Title", "external=maybe", "t")
	if err == nil || !strings.HasPrefix(err.Error(), `orm: field "Title" fts tag external="maybe": `) {
		t.Errorf("fts flag err = %v", err)
	}
}
