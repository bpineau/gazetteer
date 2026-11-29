package fixtab

import (
	"bytes"
	"testing"
)

type tier string

type entry struct {
	Label  string
	Rate   float64
	Count  int
	Small  int8
	Year   uint16
	Flag   bool
	Tier   tier
	hidden int
}

func TestRowsRoundTrip(t *testing.T) {
	t.Parallel()
	in := map[string]entry{
		"75056": {Label: "Paris", Rate: 2.6995, Count: -4, Small: -3, Year: 2024, Flag: true, Tier: "A"},
		"01001": {},
	}
	rows, err := NewRows(5, "m", in)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Len() != 2 || rows.Meta() != "m" {
		t.Fatalf("Len %d, Meta %q", rows.Len(), rows.Meta())
	}
	for k, want := range in {
		want.hidden = 0
		got, ok := rows.Lookup(k)
		if !ok || got != want {
			t.Errorf("Lookup(%q) = %+v, %v, want %+v", k, got, ok, want)
		}
	}
	if _, ok := rows.Lookup("99999"); ok {
		t.Error("unknown key found")
	}
	n := 0
	for k, e := range rows.All() {
		if e != in[k] {
			t.Errorf("All()[%q] = %+v", k, e)
		}
		n++
	}
	if n != 2 {
		t.Errorf("All yielded %d rows", n)
	}
}

func TestRowsLookupDoesNotAllocate(t *testing.T) {
	rows, err := NewRows(5, "", map[string]entry{"75056": {Label: "Paris", Rate: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(100, func() { rows.Lookup("75056") }); n != 0 {
		t.Errorf("Lookup allocates %v times", n)
	}
}

func TestRowsRejectsMismatch(t *testing.T) {
	t.Parallel()
	type other struct{ Rate string }
	var buf bytes.Buffer
	if err := EncodeRows(&buf, 5, "", map[string]entry{"75056": {}}); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRows[other](buf.String()); err == nil {
		t.Error("a column of another kind was accepted")
	}
	type nested struct{ M map[string]int }
	if _, err := NewRows(5, "", map[string]nested{}); err == nil {
		t.Error("a map field was accepted")
	}
}
