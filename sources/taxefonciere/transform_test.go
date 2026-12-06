package taxefonciere

import (
	"bytes"
	"context"
	"io"
	"maps"
	"math"
	"os"
	"testing"
)

// closeEnough reports whether two rate/ratio values agree within float
// noise. Per-commune medians are stored unrounded, so the even-count mean
// (e.g. (2.44+2.67)/2 = 2.5549999999999997) must be compared with a
// tolerance even though it serializes to "2.555".
func closeEnough(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// fixtureRawSet serves a single named file from testdata, implementing
// dataset.RawSet for the transform under test.
type fixtureRawSet struct{ path string }

func (f fixtureRawSet) Open(string) (io.ReadCloser, error) { return os.Open(f.path) }

// decodeV1 opens a V1 table in its JSON shape, for assertions on its maps.
func decodeV1(t *testing.T, b []byte) v1File {
	t.Helper()
	idx, err := parseV1(string(b))
	if err != nil {
		t.Fatalf("decode v1: %v", err)
	}
	f := v1File{Meta: idx.Meta, DeptFallback: idx.DeptFallback, Communes: map[string]float64{}}
	for insee, r := range idx.communes.All() {
		f.Communes[insee] = r.VL
	}
	return f
}

// decodeV2 opens a V2 table in its JSON shape, for assertions on its maps.
func decodeV2(t *testing.T, b []byte) v2File {
	t.Helper()
	idx, err := parseV2(string(b))
	if err != nil {
		t.Fatalf("decode v2: %v", err)
	}
	return v2File{Meta: idx.Meta, DeptFallback: idx.DeptFallback, Communes: maps.Collect(idx.communes.All())}
}

func TestTransformV1_Golden(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := transformV1(context.Background(), fixtureRawSet{"testdata/taxe_fonciere_tarifs_sample.json"}, &buf); err != nil {
		t.Fatalf("transformV1: %v", err)
	}
	if err := validateV1(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("validateV1: %v", err)
	}
	idx := decodeV1(t, buf.Bytes())

	// Per-commune value = median vl_au_m2 across the commune's rows. INSEE is
	// departement (zero-padded; "2A"/DOM kept) + zero-padded code_commune.
	// The row with a null vl_au_m2 (62999) must be skipped.
	wantCommunes := map[string]float64{
		"62426":  2.555, // median(2.67,2.44,1.37,2.74) = (2.44+2.67)/2
		"62428":  3.0,   // median(2.0,3.0,4.0)
		"01004":  2.13,  // dept "1" -> "01"; single row
		"2A008":  2.515, // Corsica: median(2.29,2.74)
		"971101": 3.5,   // DOM: dept "971" + "101"
	}
	if len(idx.Communes) != len(wantCommunes) {
		t.Fatalf("communes = %d, want %d (null-vl row must be skipped)", len(idx.Communes), len(wantCommunes))
	}
	for insee, want := range wantCommunes {
		if got := idx.Communes[insee]; !closeEnough(got, want) {
			t.Errorf("commune %s = %v, want %v", insee, got, want)
		}
	}

	// dept_fallback = median of commune medians, rounded to 3 decimals
	// (round-half-to-even), keyed by deptFromInsee (2A/2B for Corsica,
	// 3-digit 971..976 for DOM).
	wantDept := map[string]float64{
		"62":  2.777, // median(2.555,3.0) = 2.7775 -> 2.777 (half-to-even)
		"01":  2.13,
		"2A":  2.515,
		"971": 3.5,
	}
	if len(idx.DeptFallback) != len(wantDept) {
		t.Fatalf("dept_fallback = %d, want %d", len(idx.DeptFallback), len(wantDept))
	}
	for dept, want := range wantDept {
		if got := idx.DeptFallback[dept]; got != want {
			t.Errorf("dept_fallback %s = %v, want %v", dept, got, want)
		}
	}

	if idx.Meta.Source != v1MetaSource {
		t.Errorf("meta.source = %q, want %q", idx.Meta.Source, v1MetaSource)
	}
	if idx.Meta.Unit != v1MetaUnit {
		t.Errorf("meta.unit = %q, want %q", idx.Meta.Unit, v1MetaUnit)
	}
}

func TestTransformV1_DeptFallbackMatchesLookupV1(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := transformV1(context.Background(), fixtureRawSet{"testdata/taxe_fonciere_tarifs_sample.json"}, &buf); err != nil {
		t.Fatalf("transformV1: %v", err)
	}
	v1, err := parseV1(buf.String())
	if err != nil {
		t.Fatalf("parseV1: %v", err)
	}
	cases := []struct {
		insee string
		want  float64
	}{
		{"2A999", 2.515},
		{"97199", 3.5},
	}
	for _, c := range cases {
		got, fb, ok := v1.LookupV1(c.insee)
		if !ok || !fb || !closeEnough(got, c.want) {
			t.Errorf("LookupV1(%s) = (%v, fb=%v, ok=%v), want (%v, true, true)", c.insee, got, fb, ok, c.want)
		}
	}
}

func TestTransformV2_Golden(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := transformV2(context.Background(), fixtureRawSet{"testdata/fiscalite_locale_sample.json"}, &buf); err != nil {
		t.Fatalf("transformV2: %v", err)
	}
	if err := validateV2(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("validateV2: %v", err)
	}
	idx := decodeV2(t, buf.Bytes())

	// Per-commune: tfpb_pct = taux_global_tfb (valid >100 % rates kept;
	// absent/non-positive omitted), teom_pct = taux_plein_teom (omitted when
	// null or non-positive).
	wantCommunes := map[string]V2Entry{
		"12003": {TFPBPct: 38.64},                 // teom null -> omitted
		"12007": {TFPBPct: 37.2, TEOMPct: 12.0},   //
		"13055": {TFPBPct: 47.87, TEOMPct: 18.1},  // Marseille commune-mère
		"13046": {TFPBPct: 46.56, TEOMPct: 14.0},  //
		"11360": {TFPBPct: 101.13, TEOMPct: 17.1}, // genuine >100 % voted rate kept
		"33000": {TFPBPct: 40.0},                  // teom 0 -> omitted
		"97411": {TFPBPct: 30.0, TEOMPct: 9.0},    // DOM
	}
	for insee, want := range wantCommunes {
		if got := idx.Communes[insee]; got != want {
			t.Errorf("commune %s = %+v, want %+v", insee, got, want)
		}
	}

	// Arrondissement aliasing: 13201..13216 inherit the Marseille mère
	// (13055) entry. The empty-INSEE row must be skipped. Total = 7 real +
	// 16 Marseille arrondissements = 23 (Lyon/Paris mères absent here).
	if got := idx.Communes["13201"]; got != (V2Entry{TFPBPct: 47.87, TEOMPct: 18.1}) {
		t.Errorf("arrondissement 13201 = %+v, want commune-mère entry", got)
	}
	if got := idx.Communes["13216"]; got != (V2Entry{TFPBPct: 47.87, TEOMPct: 18.1}) {
		t.Errorf("arrondissement 13216 = %+v, want commune-mère entry", got)
	}
	if _, ok := idx.Communes[""]; ok {
		t.Error("empty-INSEE row must be skipped")
	}
	if len(idx.Communes) != 23 {
		t.Fatalf("communes = %d, want 23 (7 real + 16 Marseille arrondissements)", len(idx.Communes))
	}

	// dept_fallback = per-dept median of each rate, rounded to 2 decimals.
	// Arrondissement aliases are excluded from the median (so dept 13 is the
	// median of 13055 + 13046 only, not weighted by the 16 aliases).
	wantDept := map[string]V2Entry{
		"12":  {TFPBPct: 37.92, TEOMPct: 12.0},  // median(38.64,37.2) ; teom median(12.0)
		"13":  {TFPBPct: 47.22, TEOMPct: 16.05}, // median(47.87,46.56) ; median(18.1,14.0)
		"11":  {TFPBPct: 101.13, TEOMPct: 17.1}, // genuine >100 % rate kept in median
		"33":  {TFPBPct: 40.0},                  // teom omitted -> no teom median
		"974": {TFPBPct: 30.0, TEOMPct: 9.0},    // DOM 3-char dept key
	}
	if len(idx.DeptFallback) != len(wantDept) {
		t.Fatalf("dept_fallback = %d, want %d", len(idx.DeptFallback), len(wantDept))
	}
	for dept, want := range wantDept {
		if got := idx.DeptFallback[dept]; got != want {
			t.Errorf("dept_fallback %s = %+v, want %+v", dept, got, want)
		}
	}

	// applyV2Defaults backstops the VLC meta fields.
	if idx.Meta.VLCTariffEURPerM2 != 90.0 {
		t.Errorf("meta.vlc_tariff = %v, want 90.0", idx.Meta.VLCTariffEURPerM2)
	}
	if idx.Meta.VLCAbattement != 0.5 {
		t.Errorf("meta.vlc_abattement = %v, want 0.5", idx.Meta.VLCAbattement)
	}
	if idx.Meta.DataYear != v2Exercice {
		t.Errorf("meta.data_year = %d, want %d", idx.Meta.DataYear, v2Exercice)
	}
}
