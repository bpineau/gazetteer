package dvfagg

import (
	"bytes"
	"testing"

	"github.com/bpineau/gazetteer/helpers/fixtab"
)

func TestParseTable_Errors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data string
	}{
		{"empty input", ""},
		{"garbage", "not a fixtab"},
		{"truncated", embedded[:min(len(embedded), 32)]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseTable(tc.data); err == nil {
				t.Fatalf("parseTable(%s) = nil error, want error", tc.name)
			}
		})
	}
}

func TestParseTable_Lookup(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	err := fixtab.EncodeRows(&buf, 5, "", map[string]dvfRow{
		"95268": {
			Dept:                  "95",
			N:                     431,
			NSmall:                169,
			PriceP25EURM2:         1984,
			PriceMedianEURM2:      2313,
			PriceP75EURM2:         2694,
			PriceMedianSmallEURM2: 2549,
		},
	})
	if err != nil {
		t.Fatalf("EncodeRows: %v", err)
	}
	idx, err := parseTable(buf.String())
	if err != nil {
		t.Fatalf("parseTable: %v", err)
	}
	r, ok := idx.Lookup("95268")
	if !ok {
		t.Fatal("95268 not found")
	}
	if r.N != 431 || r.PriceMedianEURM2 != 2313 || r.PriceMedianSmallEURM2 != 2549 || r.NSmall != 169 || r.Dept != "95" {
		t.Fatalf("bad row: %+v", r)
	}
	if _, ok := idx.Lookup("00000"); ok {
		t.Fatal("unknown INSEE should miss")
	}
}

func TestIndex_Codes(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	codes := idx.Codes()
	if len(codes) < 3 {
		t.Fatalf("want >=3 codes, got %d", len(codes))
	}
	found := false
	for i, c := range codes {
		if i > 0 && codes[i-1] >= c {
			t.Fatalf("Codes() not strictly sorted at %d: %q >= %q", i, codes[i-1], c)
		}
		if c == "95268" {
			found = true
		}
	}
	if !found {
		t.Fatal("95268 missing from Codes()")
	}
}

func TestLoad_Embedded(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if idx.Count() != 9495 {
		t.Errorf("Count() = %d, want 9495", idx.Count())
	}
	if _, ok := idx.Lookup("95268"); !ok {
		t.Fatal("embedded row 95268 missing")
	}
}
