package fixtab

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func encode(t *testing.T, cols []Column, rows map[string][]Value) *Table {
	t.Helper()
	var buf bytes.Buffer
	if err := Encode(&buf, 5, "m", cols, rows); err != nil {
		t.Fatal(err)
	}
	tab, err := Open(buf.String())
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

var cols = []Column{{"n", Int}, {"rate", Float}, {"label", String}}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tab := encode(t, cols, map[string][]Value{
		"75056": {I(-3), F(2.6995), S("Paris")},
		"01001": {I(0), {}, S("")},
		"2A004": {{}, F(math.Inf(1)), S("Paris")},
	})
	if tab.Meta() != "m" {
		t.Errorf("Meta = %q", tab.Meta())
	}
	if tab.Len() != 3 {
		t.Fatalf("Len = %d", tab.Len())
	}
	r, ok := tab.Row("75056")
	if !ok {
		t.Fatal("Row(75056) missing")
	}
	if v, ok := tab.Int(r, 0); !ok || v != -3 {
		t.Errorf("Int = %d, %v", v, ok)
	}
	if v, ok := tab.Float(r, 1); !ok || v != 2.6995 {
		t.Errorf("Float = %v, %v", v, ok)
	}
	if v, ok := tab.String(r, 2); !ok || v != "Paris" {
		t.Errorf("String = %q, %v", v, ok)
	}
	r, _ = tab.Row("01001")
	if v, ok := tab.Int(r, 0); !ok || v != 0 {
		t.Errorf("present zero Int = %d, %v", v, ok)
	}
	if _, ok := tab.Float(r, 1); ok {
		t.Error("absent Float reads as present")
	}
	if v, ok := tab.String(r, 2); !ok || v != "" {
		t.Errorf("present empty String = %q, %v", v, ok)
	}
	r, _ = tab.Row("2A004")
	if _, ok := tab.Int(r, 0); ok {
		t.Error("absent Int reads as present")
	}
	if tab.Key(r) != "2A004" {
		t.Errorf("Key = %q", tab.Key(r))
	}
	for _, miss := range []string{"00000", "99999", "7505", "750560", "", "75056\x00"} {
		if _, ok := tab.Row(miss); ok {
			t.Errorf("Row(%q) found", miss)
		}
	}
	if c, ok := tab.Column("rate"); !ok || c != 1 {
		t.Errorf("Column(rate) = %d, %v", c, ok)
	}
}

func TestReadsDoNotAllocate(t *testing.T) {
	tab := encode(t, cols, map[string][]Value{"75056": {I(1), F(2), S("x")}, "01001": {I(1), F(2), S("y")}})
	n := testing.AllocsPerRun(100, func() {
		r, _ := tab.Row("75056")
		tab.Int(r, 0)
		tab.Float(r, 1)
		tab.String(r, 2)
	})
	if n != 0 {
		t.Errorf("reads allocate %v times", n)
	}
}

func TestEncodeRejects(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := Encode(&buf, 5, "m", cols, map[string][]Value{"750561": {I(1), F(1), S("")}}); err == nil {
		t.Error("long key accepted")
	}
	if err := Encode(&buf, 5, "m", cols, map[string][]Value{"75056": {I(1)}}); err == nil {
		t.Error("short row accepted")
	}
}

func TestOpenRejectsCorruptTables(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := Encode(&buf, 5, "m", cols, map[string][]Value{"75056": {I(1), F(2), S("Paris")}}); err != nil {
		t.Fatal(err)
	}
	full := buf.String()
	for n := range len(full) {
		if _, err := Open(full[:n]); err == nil && n < len(full)-len("Paris") {
			t.Errorf("Open accepted a table truncated to %d of %d bytes", n, len(full))
		}
	}
	if _, err := Open("JSON" + full[4:]); err == nil {
		t.Error("Open accepted a bad magic")
	}
}

func TestRowBoundsPanic(t *testing.T) {
	t.Parallel()
	tab := encode(t, cols, map[string][]Value{"75056": {I(1), F(2), S("x")}})
	defer func() {
		if recover() == nil {
			t.Error("Has(1, 0) on one row did not panic")
		}
	}()
	tab.Has(1, 0)
}

func TestShortKeysArePadded(t *testing.T) {
	t.Parallel()
	tab := encode(t, cols, map[string][]Value{"75056": {I(1), F(1), S("a")}, "7505": {I(2), F(2), S("b")}, "75": {I(3), F(3), S("c")}})
	for k, want := range map[string]int64{"75056": 1, "7505": 2, "75": 3} {
		r, ok := tab.Row(k)
		if !ok {
			t.Fatalf("Row(%q) missing", k)
		}
		if v, _ := tab.Int(r, 0); v != want || tab.Key(r) != k {
			t.Errorf("Row(%q) = key %q, n %d", k, tab.Key(r), v)
		}
	}
	for _, miss := range []string{"7", "750", "75057"} {
		if _, ok := tab.Row(miss); ok {
			t.Errorf("Row(%q) found", miss)
		}
	}
}

func TestBlobAndPrefix(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 70_000)
	tab := encode(t, []Column{{"g", Blob}}, map[string][]Value{
		"10a01": {S(big)}, "10a02": {S("small")}, "10b01": {{}}, "11a01": {S("")},
	})
	r, _ := tab.Row("10a01")
	if v, ok := tab.String(r, 0); !ok || v != big {
		t.Errorf("big blob = %d bytes, %v", len(v), ok)
	}
	for prefix, want := range map[string][2]int{"10a": {0, 2}, "10": {0, 3}, "10b": {2, 3}, "11": {3, 4}, "12": {4, 4}, "": {0, 4}} {
		if lo, hi := tab.Prefix(prefix); lo != want[0] || hi != want[1] {
			t.Errorf("Prefix(%q) = [%d, %d), want [%d, %d)", prefix, lo, hi, want[0], want[1])
		}
	}
	var buf bytes.Buffer
	if err := Encode(&buf, 5, "", []Column{{"s", String}}, map[string][]Value{"10a01": {S(big)}}); err == nil {
		t.Error("a String cell over 64 KiB was accepted")
	}
}

func TestRowsBlobTag(t *testing.T) {
	t.Parallel()
	type geo struct {
		Name string
		G    string `fixtab:"blob"`
	}
	big := strings.Repeat("y", 100_000)
	rows, err := NewRows(5, "", map[string]geo{"75056": {"Paris", big}})
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := rows.Lookup("75056"); !ok || g.G != big || g.Name != "Paris" {
		t.Errorf("Lookup = %q, %d bytes, %v", g.Name, len(g.G), ok)
	}
}
