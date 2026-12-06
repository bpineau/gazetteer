package taxefonciere

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
)

// TestLoad smokes the embedded datasets.
func TestLoad(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if idx == nil || idx.V1 == nil || idx.V2 == nil {
		t.Fatalf("nil index components: %+v", idx)
	}
	if got := idx.V2.CountCommunesV2(); got < 30000 {
		t.Errorf("CountCommunesV2 = %d, want ≥ 30 000", got)
	}
	if got := idx.V1.CountCommunesV1(); got < 5000 {
		t.Errorf("CountCommunesV1 = %d, want ≥ 5 000", got)
	}
	if idx.V2.Meta.VLCTariffEURPerM2 <= 0 {
		t.Errorf("VLCTariffEURPerM2 = %.2f, want > 0", idx.V2.Meta.VLCTariffEURPerM2)
	}
	if idx.V2.Meta.VLCAbattement <= 0 || idx.V2.Meta.VLCAbattement > 1 {
		t.Errorf("VLCAbattement = %.2f, want in (0,1]", idx.V2.Meta.VLCAbattement)
	}
}

// TestQuery_V2HappyPath exercises the V2 commune-hit happy path.
func TestQuery_V2HappyPath(t *testing.T) {
	t.Parallel()
	surf := 60.0
	l := gazetteer.Listing{
		INSEE:        "91228", // Évry-Courcouronnes.
		SurfaceM2:    &surf,
		PropertyType: gazetteer.PropertyApartment,
	}
	res, err := Query(context.Background(), Options{}, l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res == nil || res.IsEmpty() {
		t.Fatalf("empty result for Évry-Courcouronnes 60 m²")
	}
	if res.UsedV1Fallback {
		t.Fatalf("unexpected V1 fallback")
	}
	if res.EstimatedEURPerYear < 500 || res.EstimatedEURPerYear > 4000 {
		t.Errorf("EstimatedEURPerYear = %.0f, want in [500, 4000]", res.EstimatedEURPerYear)
	}
	if res.TEOMEURPerYear < 50 || res.TEOMEURPerYear > 1000 {
		t.Errorf("TEOMEURPerYear = %.0f, want in [50, 1000]", res.TEOMEURPerYear)
	}
	if res.Confidence != ConfidenceHigh {
		t.Errorf("Confidence = %q, want %q", res.Confidence, ConfidenceHigh)
	}
	if res.Evidence.PathUsed != "v2_commune" {
		t.Errorf("PathUsed = %q, want v2_commune", res.Evidence.PathUsed)
	}
}

// TestQuery_V2DeptFallback exercises the dept fallback when the
// commune row is missing in V2. Synthetic INSEE in dept 91 (Essonne)
// should still resolve via the V2 dept median.
func TestQuery_V2DeptFallback(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Find a (synthetic) INSEE NOT in V2 communes but where dept is
	// covered by the V2 fallback. We pick a fictional Essonne INSEE.
	syntheticINSEE := "91999"
	if _, hit := idx.V2.communes.Lookup(syntheticINSEE); hit {
		t.Skip("91999 actually exists in V2 communes")
	}
	if _, hit := idx.V2.DeptFallback["91"]; !hit {
		t.Skip("V2 dept fallback missing dept 91")
	}
	surf := 50.0
	l := gazetteer.Listing{INSEE: syntheticINSEE, SurfaceM2: &surf}
	res, err := Query(context.Background(), Options{}, l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res == nil || res.IsEmpty() {
		t.Fatalf("empty result, want dept fallback")
	}
	if !res.UsedDeptFallback {
		t.Errorf("UsedDeptFallback = false, want true")
	}
	if res.Confidence != ConfidenceMedium {
		t.Errorf("Confidence = %q, want %q", res.Confidence, ConfidenceMedium)
	}
	if res.Evidence.PathUsed != "v2_dept" {
		t.Errorf("PathUsed = %q, want v2_dept", res.Evidence.PathUsed)
	}
}

// TestQuery_NoneFound returns a none-confidence result for a synthetic
// INSEE where even the dept lookup misses.
func TestQuery_NoneFound(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// 99xxx is not a real dept in the V2 + V1 indexes.
	syntheticINSEE := "99999"
	if _, hit := idx.V2.communes.Lookup(syntheticINSEE); hit {
		t.Skip("99999 unexpectedly in V2")
	}
	if _, hit := idx.V2.DeptFallback["99"]; hit {
		t.Skip("dept 99 in V2 fallback - adjust test fixture")
	}
	surf := 50.0
	l := gazetteer.Listing{INSEE: syntheticINSEE, SurfaceM2: &surf}
	res, err := Query(context.Background(), Options{}, l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res == nil {
		t.Fatalf("nil result, want non-nil empty result")
	}
	if !res.IsEmpty() {
		t.Errorf("IsEmpty = false, want true for synthetic INSEE")
	}
	if res.Confidence != ConfidenceNone {
		t.Errorf("Confidence = %q, want %q", res.Confidence, ConfidenceNone)
	}
}

// TestQuery_InsufficientInputs rejects empty INSEE / zero surface.
func TestQuery_InsufficientInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		l    gazetteer.Listing
	}{
		{"empty INSEE", gazetteer.Listing{}},
		{"zero surface", gazetteer.Listing{INSEE: "91228"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Query(context.Background(), Options{}, c.l)
			if !errors.Is(err, gazetteer.ErrInsufficientInputs) {
				t.Fatalf("err = %v, want ErrInsufficientInputs", err)
			}
		})
	}
}

// TestQuery_FiniteOutput guards against non-finite outputs.
func TestQuery_FiniteOutput(t *testing.T) {
	t.Parallel()
	surf := 60.0
	l := gazetteer.Listing{INSEE: "91228", SurfaceM2: &surf}
	res, err := Query(context.Background(), Options{}, l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if math.IsNaN(res.EstimatedEURPerYear) || math.IsInf(res.EstimatedEURPerYear, 0) {
		t.Errorf("non-finite EstimatedEURPerYear: %v", res.EstimatedEURPerYear)
	}
	if math.IsNaN(res.TEOMEURPerYear) || math.IsInf(res.TEOMEURPerYear, 0) {
		t.Errorf("non-finite TEOMEURPerYear: %v", res.TEOMEURPerYear)
	}
}

// TestDeptFromInsee pins the dept-extraction logic for métropole +
// Corsica + DOM-TOM.
func TestDeptFromInsee(t *testing.T) {
	t.Parallel()
	cases := []struct {
		insee string
		want  string
	}{
		{"75056", "75"},
		{"91228", "91"},
		{"2A004", "2A"},
		{"2B001", "2B"},
		{"97411", "974"},
		{"98801", "988"},
		{"", ""},
		{"1", ""},
	}
	for _, c := range cases {
		if got := deptFromInsee(c.insee); got != c.want {
			t.Errorf("deptFromInsee(%q) = %q, want %q", c.insee, got, c.want)
		}
	}
}

// TestQuery_V1FallbackCarriesNoEstimate pins the unit of the V1 branch: its
// artifact is a valeur locative tariff (a tax base before rate and
// abattement), so tariff × surface is not the tax due and must not be
// published as EstimatedEURPerYear.
func TestQuery_V1FallbackCarriesNoEstimate(t *testing.T) {
	t.Parallel()
	idx := &Index{
		V1: NewV1Index(V1Meta{}, map[string]float64{"99001": 90}, nil),
		V2: &V2Index{},
	}
	surface := 50.0
	res, err := Query(context.Background(), Options{Index: idx}, gazetteer.Listing{INSEE: "99001", SurfaceM2: &surface})
	if err != nil {
		t.Fatal(err)
	}
	if res.EstimatedEURPerYear != 0 || !res.IsEmpty() || res.Confidence != ConfidenceNone {
		t.Errorf("V1 fallback: estimate %v, empty %v, confidence %q; want 0, true, none", res.EstimatedEURPerYear, res.IsEmpty(), res.Confidence)
	}
	if !res.UsedV1Fallback || res.VLEURPerM2 != 90 || res.Evidence.PathUsed != "v1_commune" {
		t.Errorf("V1 fallback: used %v, VL %v, path %q; want true, 90, v1_commune", res.UsedV1Fallback, res.VLEURPerM2, res.Evidence.PathUsed)
	}
}

// TestQuery_V2HighRatesKeptAndMissingTFPBFallsBackToDept pins two invariants:
// (1) genuine >100% voted TFPB rates (11360 at 101.13%, 11369 at 100.83%) are
// preserved in the embedded V2 table and returned at ConfidenceHigh, and
// (2) when a commune row carries no TFPB rate (TFPBPct <= 0), LookupV2 falls
// back to the department median TFPB at ConfidenceMedium while keeping the
// commune's own TEOM, instead of returning 0 EUR/year at ConfidenceHigh.
func TestQuery_V2HighRatesKeptAndMissingTFPBFallsBackToDept(t *testing.T) {
	t.Parallel()
	surf := 60.0
	for _, tc := range []struct {
		insee    string
		wantTFPB float64
	}{
		{"11360", 101.13},
		{"11369", 100.83},
	} {
		t.Run(tc.insee, func(t *testing.T) {
			res, err := Query(context.Background(), Options{}, gazetteer.Listing{
				INSEE:     tc.insee,
				SurfaceM2: &surf,
			})
			if err != nil {
				t.Fatalf("Query(%s): %v", tc.insee, err)
			}
			if res.UsedDeptFallback {
				t.Errorf("UsedDeptFallback = true, want false")
			}
			if res.Confidence != ConfidenceHigh {
				t.Errorf("Confidence = %q, want %q", res.Confidence, ConfidenceHigh)
			}
			if res.Evidence.PathUsed != "v2_commune" {
				t.Errorf("PathUsed = %q, want v2_commune", res.Evidence.PathUsed)
			}
			if res.TauxTFPBApplied != tc.wantTFPB {
				t.Errorf("TauxTFPBApplied = %v, want %v", res.TauxTFPBApplied, tc.wantTFPB)
			}
			if res.TauxTEOMApplied != 17.1 {
				t.Errorf("TauxTEOMApplied = %v, want 17.1", res.TauxTEOMApplied)
			}
			if res.EstimatedEURPerYear <= 0 {
				t.Errorf("EstimatedEURPerYear = %v, want > 0", res.EstimatedEURPerYear)
			}
		})
	}

	// Synthetic row with absent TFPB (0) and present TEOM falls back to dept
	// median TFPB at ConfidenceMedium while preserving the commune's TEOM.
	meta := V2Meta{VLCTariffEURPerM2: 90, VLCAbattement: 0.5}
	idxFallback := &Index{
		V1: &V1Index{},
		V2: NewV2Index(meta,
			map[string]V2Entry{"11999": {TEOMPct: 14.5}},
			map[string]V2Entry{"11": {TFPBPct: 62.31, TEOMPct: 17.78}},
		),
	}
	resFb, err := Query(context.Background(), Options{Index: idxFallback}, gazetteer.Listing{INSEE: "11999", SurfaceM2: &surf})
	if err != nil {
		t.Fatalf("Query(missing-tfpb-with-dept): %v", err)
	}
	if !resFb.UsedDeptFallback || resFb.Confidence != ConfidenceMedium || resFb.Evidence.PathUsed != "v2_dept" {
		t.Errorf("missing-tfpb fallback: fb=%v conf=%q path=%q; want true, medium, v2_dept",
			resFb.UsedDeptFallback, resFb.Confidence, resFb.Evidence.PathUsed)
	}
	if resFb.TauxTFPBApplied != 62.31 || resFb.TauxTEOMApplied != 14.5 {
		t.Errorf("missing-tfpb rates: tfpb=%v teom=%v; want 62.31, 14.5", resFb.TauxTFPBApplied, resFb.TauxTEOMApplied)
	}

	// When neither commune nor department has a positive TFPB rate, V2 must
	// not publish a 0 EUR/year estimate at ConfidenceHigh.
	idxNone := &Index{
		V1: &V1Index{},
		V2: NewV2Index(meta,
			map[string]V2Entry{"11999": {TEOMPct: 17.1}},
			map[string]V2Entry{"11": {TEOMPct: 17.1}},
		),
	}
	res, err := Query(context.Background(), Options{Index: idxNone}, gazetteer.Listing{INSEE: "11999", SurfaceM2: &surf})
	if err != nil {
		t.Fatalf("Query(no-tfpb): %v", err)
	}
	if !res.IsEmpty() || res.Confidence != ConfidenceNone {
		t.Errorf("no-tfpb: IsEmpty=%v Confidence=%q, want true / ConfidenceNone", res.IsEmpty(), res.Confidence)
	}
}

// TestV1EmbeddedDeptFallbackCorsicaAndDOM pins that V1 dept fallback keys match
// deptFromInsee for Corsica (2A/2B) and DOM (971..976).
func TestV1EmbeddedDeptFallbackCorsicaAndDOM(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, insee := range []string{"2A999", "2B999", "97199", "97499"} {
		vl, fb, ok := idx.V1.LookupV1(insee)
		if !ok || !fb || vl <= 0 {
			t.Errorf("LookupV1(%s) = (%v, fb=%v, ok=%v), want >0, true, true", insee, vl, fb, ok)
		}
	}
}
