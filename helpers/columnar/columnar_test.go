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
