package communes

import (
	"bytes"
	"strings"
	"testing"
)

// TestCityZip_KnownCommunes exercises the happy path on a handful of
// well-known (city, dept) pairs: Vierzon 18100, Saint-Amand-Montrond
// 18200, Perceneige 89260, Vincennes 94300. These are all single-INSEE
// / single-CP communes.
func TestCityZip_KnownCommunes(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	cases := []struct {
		name, dept, wantCP string
	}{
		{"Vierzon", "18", "18100"},
		{"Saint-Amand-Montrond", "18", "18200"},
		{"Perceneige", "89", "89260"},
		{"Vincennes", "94", "94300"},
		{"Levallois-Perret", "92", "92300"},
	}
	for _, tc := range cases {
		got, ok := tbl.CityZip(tc.name, tc.dept)
		if !ok {
			t.Errorf("CityZip(%q, %q) = (%q, false), want (%q, true)", tc.name, tc.dept, got, tc.wantCP)
			continue
		}
		if got != tc.wantCP {
			t.Errorf("CityZip(%q, %q) = %q, want %q", tc.name, tc.dept, got, tc.wantCP)
		}
	}
}

// TestCityZip_AccentAndCase exercises the normalization rules: accent
// folding, case folding, and punctuation tolerance must all converge
// on the same lookup result. L'Abergement-Clémenciat (01001) is a
// single-CP commune carrying accents - exactly the shape the licitor
// fallback faces on rural payloads.
func TestCityZip_AccentAndCase(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"L'Abergement-Clémenciat",
		"l'abergement-clémenciat",
		"L'ABERGEMENT-CLEMENCIAT",
		"L Abergement Clemenciat",
	}
	want := "01400"
	for _, in := range cases {
		got, ok := tbl.CityZip(in, "01")
		if !ok || got != want {
			t.Errorf("CityZip(%q,01) = (%q,%v), want (%q,true)", in, got, ok, want)
		}
	}
}

// TestCityZip_AmbiguousMultiCPRefuses asserts that multi-CP communes
// (other than the consolidated Paris case) also refuse. Évry-
// Courcouronnes (INSEE 91228) carries 91000 + 91080, so the
// conservative posture must hold.
func TestCityZip_AmbiguousMultiCPRefuses(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := tbl.CityZip("Évry-Courcouronnes", "91"); ok || got != "" {
		t.Errorf("CityZip(Évry-Courcouronnes,91) = (%q,%v), want (\"\",false) since CP is ambiguous", got, ok)
	}
}

// TestCityZip_MultiCPRefuses asserts the function returns "" when the
// resolved commune carries multiple postal codes. Paris (INSEE 75056)
// has 21 CPs (75001..75020 + 75116); the conservative posture is to
// refuse rather than guess.
func TestCityZip_MultiCPRefuses(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := tbl.CityZip("Paris", "75"); ok || got != "" {
		t.Errorf("CityZip(Paris,75) = (%q,%v), want (\"\",false)", got, ok)
	}
}

// TestCityZip_WrongDeptMisses asserts a city in the wrong department
// produces a miss. Vierzon is in dept 18; querying it under dept 75
// must not return its 18100 CP.
func TestCityZip_WrongDeptMisses(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := tbl.CityZip("Vierzon", "75"); ok || got != "" {
		t.Errorf("CityZip(Vierzon,75) = (%q,%v), want (\"\",false)", got, ok)
	}
}

// TestCityZip_UnknownCityMisses asserts an unknown city produces a
// miss without panicking.
func TestCityZip_UnknownCityMisses(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := tbl.CityZip("Atlantis-sur-Mer", "75"); ok || got != "" {
		t.Errorf("CityZip(Atlantis,75) = (%q,%v), want (\"\",false)", got, ok)
	}
}

// TestCityZip_EmptyInputsAndNil exercises the early-return branches:
// empty city, empty dept, nil receiver. None must panic; all must
// return the empty-zero pair.
func TestCityZip_EmptyInputsAndNil(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := tbl.CityZip("", "75"); ok || got != "" {
		t.Errorf("CityZip(\"\", 75) = (%q,%v), want (\"\",false)", got, ok)
	}
	if got, ok := tbl.CityZip("Vierzon", ""); ok || got != "" {
		t.Errorf("CityZip(Vierzon,\"\") = (%q,%v), want (\"\",false)", got, ok)
	}
	var nilTbl *Table
	if got, ok := nilTbl.CityZip("Vierzon", "18"); ok || got != "" {
		t.Errorf("nil receiver = (%q,%v), want (\"\",false)", got, ok)
	}
}

// TestZipForINSEE covers the direct INSEE→CP lookup that backs CityZip.
// Includes the unambiguous case, the multi-CP case (75056 Paris), and
// the unknown-INSEE case.
func TestZipForINSEE(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	// Vierzon: single CP.
	cp, ambig, ok := tbl.ZipForINSEE("18279")
	if !ok || ambig || cp != "18100" {
		t.Errorf("ZipForINSEE(18279) = (%q,%v,%v), want (18100,false,true)", cp, ambig, ok)
	}
	// Paris (consolidated INSEE): multi-CP.
	cp, ambig, ok = tbl.ZipForINSEE("75056")
	if !ok || !ambig {
		t.Errorf("ZipForINSEE(75056) ambiguous=true expected, got (%q,%v,%v)", cp, ambig, ok)
	}
	// Unknown.
	cp, ambig, ok = tbl.ZipForINSEE("99999")
	if ok || cp != "" {
		t.Errorf("ZipForINSEE(99999) = (%q,%v,%v), want (\"\",_,false)", cp, ambig, ok)
	}
	// Empty.
	cp, _, ok = tbl.ZipForINSEE("")
	if ok || cp != "" {
		t.Errorf("ZipForINSEE(\"\") = (%q,%v), want (\"\",false)", cp, ok)
	}
}

// TestAltZipsForINSEE asserts the alternate-CP enumeration for Paris.
// Defensive-copy semantics are mirrored from CityDepts.
func TestAltZipsForINSEE(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	alts := tbl.AltZipsForINSEE("75056")
	if len(alts) < 20 {
		t.Errorf("Paris (75056) should expose 20+ alt zips, got %d", len(alts))
	}
	// Verify defensive copy.
	if len(alts) > 0 {
		alts[0] = "ZZZZZ"
		again := tbl.AltZipsForINSEE("75056")
		if len(again) == 0 || again[0] == "ZZZZZ" {
			t.Error("AltZipsForINSEE must return a defensive copy")
		}
	}
	// Single-CP commune: nil alts.
	if alts := tbl.AltZipsForINSEE("18279"); alts != nil {
		t.Errorf("Vierzon (18279) has no alt zips, got %v", alts)
	}
	// Nil receiver / empty.
	var nilTbl *Table
	if alts := nilTbl.AltZipsForINSEE("75056"); alts != nil {
		t.Errorf("nil receiver = %v, want nil", alts)
	}
}

// TestEmbeddedInseeCPFxt is a drift-detector against a botched embed
// directive. Mirrors TestEmbeddedFranceFxt.
func TestEmbeddedInseeCPFxt(t *testing.T) {
	if len(inseeCPFxt) < 4 {
		t.Fatal("embedded insee_cp.fxt is empty")
	}
	if !strings.HasPrefix(inseeCPFxt, "FXT1") {
		t.Errorf("insee_cp.fxt magic = %q, want FXT1", inseeCPFxt[:4])
	}
}

// TestEncodeInseeCPCSV_Errors covers the structural failure modes of
// the in-repo CP encoder: empty input, bad header, and empty body, plus
// round-trip through openInseeCPFxt.
func TestEncodeInseeCPCSV_Errors(t *testing.T) {
	var buf bytes.Buffer
	if err := encodeInseeCPCSV(strings.NewReader(""), &buf); err == nil {
		t.Error("empty input should error")
	}
	if err := encodeInseeCPCSV(strings.NewReader("foo,bar\n00001,18100\n"), &buf); err == nil {
		t.Error("bad header should error")
	}
	if err := encodeInseeCPCSV(strings.NewReader("insee,cp\n"), &buf); err == nil {
		t.Error("header-only (empty body) should error")
	}
	// Happy mini-encode with an alt-CP row.
	buf.Reset()
	err := encodeInseeCPCSV(strings.NewReader(
		"insee,cp,cps_alt\n"+
			"00001,18100,\n"+
			"00002,75001,75002|75003\n",
	), &buf)
	if err != nil {
		t.Fatalf("encode mini: %v", err)
	}
	store, err := openInseeCPFxt(buf.String())
	if err != nil {
		t.Fatalf("openInseeCPFxt: %v", err)
	}
	if cp, ok := store.primary("00001"); !ok || cp != "18100" {
		t.Errorf("00001 = (%q,%v), want (18100,true)", cp, ok)
	}
	if alts, ok := store.alts("00002"); !ok || alts != "75002|75003" {
		t.Errorf("00002 alts = %q, want 75002|75003", alts)
	}
	if _, ok := store.alts("00001"); ok {
		t.Error("00001 has no alternate postcode")
	}
}
