package columnar

import (
	"maps"
	"testing"
)

func TestLookupRoundTrip(t *testing.T) {
	t.Parallel()
	rows := map[string]map[string]int{
		"75056": {"a": 1, "b": 0, "c": 3},
		"01001": {"b": 2},
		"01002": {},
	}
	tab := New(rows)
	if tab.Len() != len(rows) {
		t.Fatalf("Len = %d, want %d", tab.Len(), len(rows))
	}
	for code, want := range rows {
		got, ok := tab.Lookup(code)
		if !ok || !maps.Equal(got, want) {
			t.Errorf("Lookup(%q) = %v, %v, want %v", code, got, ok, want)
		}
	}
	if _, ok := tab.Lookup("99999"); ok {
		t.Error("Lookup of an unknown code: ok = true")
	}
}

func TestRowsFollowSortedCodes(t *testing.T) {
	t.Parallel()
	tab := New(map[string]map[string]float64{"b": {"x": 1}, "a": {"x": 2}, "c": nil})
	for i, code := range []string{"a", "b", "c"} {
		if r, ok := tab.Row(code); !ok || r != i {
			t.Errorf("Row(%q) = %d, %v, want %d", code, r, ok, i)
		}
	}
}

func TestLookupReturnsACopy(t *testing.T) {
	t.Parallel()
	tab := New(map[string]map[string]int{"x": {"k": 1}})
	m, _ := tab.Lookup("x")
	m["k"] = 99
	if again, _ := tab.Lookup("x"); again["k"] != 1 {
		t.Errorf("table mutated through a returned map: %v", again)
	}
}

func TestNilTable(t *testing.T) {
	t.Parallel()
	var tab *Table[string, int]
	if tab.Len() != 0 {
		t.Error("nil Len != 0")
	}
	if _, ok := tab.Lookup("x"); ok {
		t.Error("nil Lookup: ok = true")
	}
}

func TestGetReadsOneCell(t *testing.T) {
	// Not parallel: AllocsPerRun refuses parallel tests.
	tab := New(map[string]map[string]int{"a": {"x": 0, "y": 2}, "b": {"y": 3}})
	r, _ := tab.Row("b")
	if v, ok := tab.Get(r, "y"); !ok || v != 3 {
		t.Errorf("Get(b, y) = %d, %v, want 3, true", v, ok)
	}
	if _, ok := tab.Get(r, "x"); ok {
		t.Error("Get(b, x): ok = true for an absent key")
	}
	a, _ := tab.Row("a")
	if v, ok := tab.Get(a, "x"); !ok || v != 0 {
		t.Errorf("Get(a, x) = %d, %v, want a present zero", v, ok)
	}
	if _, ok := tab.Get(a, "unknown"); ok {
		t.Error("Get of a key no row has: ok = true")
	}
	if n := testing.AllocsPerRun(100, func() { tab.Get(r, "y") }); n != 0 {
		t.Errorf("Get allocates %v times", n)
	}
}

func TestRowBoundsPanic(t *testing.T) {
	t.Parallel()
	for _, tab := range []*Table[string, int]{
		New(map[string]map[string]int{"a": {"x": 1}, "b": {"x": 2}}),
		New(map[string]map[string]int{"a": nil}),
	} {
		for _, r := range []int{-1, tab.Len()} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("At(%d) on %d rows did not panic", r, tab.Len())
					}
				}()
				tab.At(r)
			}()
		}
	}
}

func TestAllYieldsEveryRow(t *testing.T) {
	t.Parallel()
	rows := map[string]map[string]int{"a": {"x": 1}, "b": {}, "c": {"x": 0, "y": 5}}
	got := map[string]map[string]int{}
	for code, m := range New(rows).All() {
		got[code] = m
	}
	if len(got) != len(rows) {
		t.Fatalf("All yielded %d rows, want %d", len(got), len(rows))
	}
	for code, want := range rows {
		if !maps.Equal(got[code], want) {
			t.Errorf("All()[%q] = %v, want %v", code, got[code], want)
		}
	}
}
