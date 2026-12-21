package search

import (
	"context"
	"testing"

	"gosqlite.org/vec"
	"liteorm.org/dialect"
)

// vectorOptions maps every dialect metric and encoding to its gosqlite/vec form.
func TestVectorOptions(t *testing.T) {
	metrics := map[dialect.VectorMetric]vec.Metric{
		dialect.VectorMetricL2:      vec.L2,
		dialect.VectorMetricCosine:  vec.Cosine,
		dialect.VectorMetricL1:      vec.Dot, // gosqlite/vec's name for L1
		dialect.VectorMetricHamming: vec.Hamming,
	}
	for m, want := range metrics {
		o, err := vectorOptions(dialect.SearchSpec{Metric: m})
		if err != nil {
			t.Fatal(err)
		}
		if o.Metric != want {
			t.Errorf("%v -> %v, want %v", m, o.Metric, want)
		}
		if o.Metric.Keyword() != m.String() {
			t.Errorf("%v -> keyword %q", m, o.Metric.Keyword())
		}
	}
	encodings := map[dialect.VectorEncoding]vec.Encoding{
		dialect.VectorEncodingFloat32: vec.JSON,
		dialect.VectorEncodingInt8:    vec.Int8,
		dialect.VectorEncodingBit:     vec.Bit,
	}
	for e, want := range encodings {
		o, err := vectorOptions(dialect.SearchSpec{Encoding: e})
		if err != nil {
			t.Fatal(err)
		}
		if o.Encoding != want {
			t.Errorf("%v -> %v, want %v", e, o.Encoding, want)
		}
	}
}

// A metric or encoding outside its set is an error on the local and the remote
// read path, never a silent L2 or float32.
func TestVectorOptionsUnknown(t *testing.T) {
	for name, spec := range map[string]dialect.SearchSpec{
		"metric":   {Name: "v", Metric: dialect.VectorMetric(9)},
		"encoding": {Name: "v", Encoding: dialect.VectorEncoding(9)},
	} {
		if o, err := vectorOptions(spec); err == nil {
			t.Errorf("%s: vectorOptions = %+v, want an error", name, o)
		}
		// The remote path converts before it touches the session.
		if _, err := (sqlScorer{}).vector(context.Background(), spec, []float32{1}, 1); err == nil {
			t.Errorf("%s: sqlScorer.vector succeeded, want an error", name)
		}
	}
}
