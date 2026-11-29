package delinquance

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestIndexJSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := NewIndex(Meta{DataYear: 2024, Indicators: []string{"burglary"}},
		map[string]Entry{"01001": {Population: 860, Rates: map[string]float64{"burglary": 7.9679}}})
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Index
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	e, ok := out.Lookup("01001")
	if out.Count() != 1 || !ok || e.Population != 860 || !maps.Equal(e.Rates, map[string]float64{"burglary": 7.9679}) {
		t.Fatalf("round trip lost the commune: count %d, %+v, %v (json %s)", out.Count(), e, ok, b)
	}
	if out.Meta.DataYear != 2024 {
		t.Errorf("Meta.DataYear = %d, want 2024", out.Meta.DataYear)
	}
}

func TestLevelDoesNotAllocate(t *testing.T) {
	idx, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(100, func() { idx.Level("92051") }); n != 0 {
		t.Errorf("Level allocates %v times per call", n)
	}
}

func BenchmarkLevelNational(b *testing.B) {
	idx, err := Load("")
	if err != nil {
		b.Fatal(err)
	}
	var codes []string
	for r := range idx.Count() {
		codes = append(codes, idx.t.Key(r))
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, c := range codes {
			idx.Level(c)
		}
	}
}
