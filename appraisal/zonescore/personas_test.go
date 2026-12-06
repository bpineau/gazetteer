package zonescore

import (
	"math"
	"testing"

	"github.com/bpineau/gazetteer/appraisal"
	"github.com/bpineau/gazetteer/sources/dvf"
	"github.com/bpineau/gazetteer/sources/oll"
	gzosm "github.com/bpineau/gazetteer/sources/osm"
)

func TestWeightsForProfile(t *testing.T) {
	t.Parallel()
	for _, name := range ProfileNames() {
		w, ok := WeightsForProfile(name)
		if !ok || len(w) != len(DefaultWeights) {
			t.Errorf("profile %q: ok=%v, %d weights, want all 6 axes", name, ok, len(w))
		}
	}
	if _, ok := WeightsForProfile("nope"); ok {
		t.Error("unknown profile returned ok=true")
	}
	// The yield profile IS the default thesis.
	if w, _ := WeightsForProfile(ProfileYield); w[AxisRendement] != DefaultWeights[AxisRendement] {
		t.Error("yield profile should equal DefaultWeights")
	}
	// The transport profile up-weights access vs the default.
	if w, _ := WeightsForProfile(ProfileTransport); w[AxisAcces] <= DefaultWeights[AxisAcces] {
		t.Errorf("transport profile acces weight %.2f, want > default %.2f", w[AxisAcces], DefaultWeights[AxisAcces])
	}
}

func TestWeightsForProfile_ReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()
	w, ok := WeightsForProfile(ProfileYield)
	if !ok {
		t.Fatal("ProfileYield missing")
	}
	orig := w[AxisRendement]
	w[AxisRendement] = 999
	if DefaultWeights[AxisRendement] != orig {
		t.Fatalf("mutating WeightsForProfile return mutated DefaultWeights: got %v, want %v",
			DefaultWeights[AxisRendement], orig)
	}
	w2, _ := WeightsForProfile(ProfileYield)
	if w2[AxisRendement] != orig {
		t.Fatalf("subsequent WeightsForProfile saw mutation: got %v, want %v", w2[AxisRendement], orig)
	}
}

// TestProfile_ShiftsComposite confirms a profile actually changes the score:
// a low-yield / high-access zone scores higher under `transport` than under
// the yield-first default.
func TestProfile_ShiftsComposite(t *testing.T) {
	t.Parallel()
	// A poor 2.4 % gross yield (price 8000 / rent 16) but excellent transit
	// (4 min to a station). The yield-first default punishes the low yield;
	// the transport profile, weighting access far higher, rewards the zone.
	d := dossier(
		okResult(dvf.Name, &dvf.Result{ValueEURPerM2Cents: new(int64(800000)), SampleSize: 20}),
		okResult(oll.Name, &oll.Result{ObservedMedianEURPerM2: 16, SampleSize: 100, Confidence: "high"}),
		okResult(gzosm.Name, &gzosm.Result{NearestTransitWalkMin: 4, NearestTransitType: "metro", NearestTransitName: "X"}),
	)
	def := Compute(d)
	tr := Compute(d, Options{Weights: Personas[ProfileTransport]})
	if tr.Composite <= def.Composite {
		t.Errorf("transport composite %.1f should exceed default %.1f for a low-yield/high-tension zone",
			tr.Composite, def.Composite)
	}
}

func TestWeightsWith(t *testing.T) {
	t.Parallel()

	// Default base, one axis tweaked: every other axis keeps its default.
	w, err := WeightsWith("", map[string]float64{AxisSecurite: 0.42})
	if err != nil {
		t.Fatalf("WeightsWith: %v", err)
	}
	if w[AxisSecurite] != 0.42 {
		t.Errorf("override not applied: %v", w[AxisSecurite])
	}
	if w[AxisRendement] != DefaultWeights[AxisRendement] {
		t.Errorf("non-overridden axis drifted: %v", w[AxisRendement])
	}
	if len(w) != len(DefaultWeights) {
		t.Errorf("weight set size = %d, want %d (complete set)", len(w), len(DefaultWeights))
	}
	// The shared presets must never be mutated.
	if DefaultWeights[AxisSecurite] == 0.42 {
		t.Error("WeightsWith mutated DefaultWeights")
	}

	// Persona base.
	w, err = WeightsWith(ProfileBalanced, nil)
	if err != nil {
		t.Fatalf("WeightsWith(balanced): %v", err)
	}
	if w[AxisRendement] != Personas[ProfileBalanced][AxisRendement] {
		t.Errorf("persona base not used")
	}

	// Errors on typos.
	if _, err := WeightsWith("nope", nil); err == nil {
		t.Error("unknown profile must error")
	}
	if _, err := WeightsWith("", map[string]float64{"securite_typo": 1}); err == nil {
		t.Error("unknown axis must error")
	}

	// Negative, NaN, and infinite weights must fail validation.
	for _, bad := range []float64{-0.1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := WeightsWith("", map[string]float64{AxisSecurite: bad}); err == nil {
			t.Errorf("WeightsWith(securite=%v) returned nil error, want validation error", bad)
		}
	}
}

func TestCompute_InvalidWeightsGuard(t *testing.T) {
	t.Parallel()
	d := dossier(
		okResult(dvf.Name, &dvf.Result{ValueEURPerM2Cents: new(int64(400000)), SampleSize: 10}),
		okResult(oll.Name, &oll.Result{ObservedMedianEURPerM2: 18, SampleSize: 100, Confidence: "high"}),
		okResult(gzosm.Name, &gzosm.Result{NearestTransitWalkMin: 4, NearestTransitType: "metro", NearestTransitName: "X"}),
	)
	// +Inf weight must not poison Composite with NaN.
	sInf := Compute(d, Options{Weights: map[string]float64{AxisRendement: math.Inf(1), AxisAcces: 1}})
	if math.IsNaN(sInf.Composite) || math.IsInf(sInf.Composite, 0) {
		t.Errorf("Compute(+Inf weight): Composite = %v, want finite", sInf.Composite)
	}
	// Negative weight on an absent axis must not deflate totalWeight and
	// inflate coverage to High.
	sNeg := Compute(d, Options{Weights: map[string]float64{
		AxisRendement:   0.5,
		AxisTension:     0.5,
		AxisSolvabilite: -0.5,
	}})
	if sNeg.Confidence == appraisal.ConfidenceHigh {
		t.Errorf("Compute(negative weight): Confidence = High, negative weight deflated denominator")
	}
}

func TestOptionsValidate(t *testing.T) {
	t.Parallel()
	if err := (Options{}).Validate(); err != nil {
		t.Errorf("zero Options.Validate() = %v, want nil", err)
	}
	if err := (Options{Weights: map[string]float64{AxisRendement: 0.5, AxisAcces: 0}}).Validate(); err != nil {
		t.Errorf("valid Options.Validate() = %v, want nil", err)
	}
	if err := (Options{Weights: map[string]float64{"bogus": 0.5}}).Validate(); err == nil {
		t.Error("unknown axis in Options.Validate() returned nil, want error")
	}
	for _, bad := range []float64{-0.01, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := (Options{Weights: map[string]float64{AxisRendement: bad}}).Validate(); err == nil {
			t.Errorf("Options.Validate(weight=%v) returned nil, want error", bad)
		}
	}
}
