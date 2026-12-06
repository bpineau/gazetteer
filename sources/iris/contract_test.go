package iris

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
)

// TestSourceContract pins the uniform per-source surface: Name /
// Version / Datasets / the typed QueryResult path.
func TestSourceContract(t *testing.T) {
	t.Parallel()
	s := NewSource(Options{})
	if s.Name() != Name {
		t.Errorf("Name() = %q, want %q", s.Name(), Name)
	}
	if s.Version() < 1 {
		t.Errorf("Version() = %d, want >= 1", s.Version())
	}
	if ds := s.Datasets(); len(ds) != 1 {
		t.Errorf("Datasets() = %d sets, want 1", len(ds))
	}

	lat, lon := 48.9355, 2.3590 // Basilique de Saint-Denis
	r, err := s.QueryResult(context.Background(), gazetteer.Listing{Lat: &lat, Lon: &lon})
	if err != nil {
		t.Fatalf("QueryResult: %v", err)
	}
	if r.IsEmpty() || r.CodeIRIS == "" {
		t.Errorf("Saint-Denis must resolve to an IRIS, got %+v", r)
	}
}

// table encodes p the way a built artifact is stored.
func table(t *testing.T, p processed) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := encodeTable(&buf, p); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidate(t *testing.T) {
	t.Parallel()

	// Not gzip at all.
	if err := validate(strings.NewReader("plain")); err == nil {
		t.Error("plain text must fail validation")
	}

	// Gzip of broken JSON.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte("{broken"))
	_ = gz.Close()
	if err := validate(&buf); err == nil {
		t.Error("broken JSON must fail validation")
	}

	// Parses, but implausibly small.
	small := processed{Iris: []irisRow{{Code: "751010101", Polygons: [][][][2]float64{{{{2, 48}, {3, 48}, {3, 49}}}}}}}
	if err := validate(bytes.NewReader(table(t, small))); err == nil || !strings.Contains(err.Error(), "4000") {
		t.Errorf("small artifact must fail the plausibility gate, got %v", err)
	}

	// A row without geometry must fail even at plausible cardinality.
	rows := make([]irisRow, 4001)
	for i := range rows {
		rows[i] = irisRow{Code: fmt.Sprintf("75%07d", i), Polygons: [][][][2]float64{{{{2, 48}, {3, 48}, {3, 49}}}}}
	}
	rows[7] = irisRow{Code: rows[7].Code} // no polygons
	if err := validate(bytes.NewReader(table(t, processed{Iris: rows}))); err == nil {
		t.Error("a geometry-less row must fail validation")
	}

	// An artifact where every IRIS has an empty Typ must fail (catches an
	// upstream schema rename like typ_iris -> type_iris).
	rows[7].Polygons = rows[0].Polygons
	if err := validate(bytes.NewReader(table(t, processed{Iris: rows}))); err == nil {
		t.Error("artifact with no type_iris/typ_iris values must fail validation")
	}

	// A fully plausible artifact passes.
	for i := range rows {
		rows[i].Typ = "H"
	}
	if err := validate(bytes.NewReader(table(t, processed{Iris: rows}))); err != nil {
		t.Errorf("plausible artifact must validate, got %v", err)
	}
}
