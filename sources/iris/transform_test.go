package iris

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
)

type fileRawSet struct{ path string }

func (f fileRawSet) Open(string) (io.ReadCloser, error) { return os.Open(f.path) }

func TestTransform_Golden(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := transform(context.Background(), fileRawSet{"testdata/iris_sample.geojson"}, &out); err != nil {
		t.Fatalf("transform: %v", err)
	}
	idx, err := parseIndex(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if idx.Count() != 2 {
		t.Fatalf("iris = %d, want 2", idx.Count())
	}
	if nom, typ, ok := idx.lookupCode("751041401"); !ok || typ != "A" {
		t.Errorf("751041401 = %q / %q, %v, want type A", nom, typ, ok)
	}
	if nom, _, ok := idx.lookupCode("930660903"); !ok || nom != "Test A" {
		t.Errorf("930660903 = %q, %v, want Test A", nom, ok)
	}
	// The transformed geometry must cover an interior point.
	if code, _, _, ok := idx.resolve(48.95, 2.05); !ok || code != "930660903" {
		t.Errorf("interior point resolves to %q, %v", code, ok)
	}
}
