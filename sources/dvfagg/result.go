package dvfagg

import (
	"math"

	"github.com/bpineau/gazetteer/appraisal"
)

// Name is the canonical Source identifier (Dossier key + registry key).
const Name = "dvfagg"

// Version bumps when the Source's internal logic changes (gates datadir reuse).
//
// History:
//   - v2: adds PriceEstimate (appraisal.PriceEstimator) so the commune
//     median can satisfy appraisal.PricePerM2 offline, and moves the
//     refresh window to 2023-2025.
//   - v3: the built-local predicate is shared with dvf (dvf.IsBuiltLocal),
//     so the two DVF-backed Sources can no longer drift apart on the same
//     dataset, and a Paris/Lyon/Marseille PARENT code is refused with
//     ErrInsufficientInputs instead of answering "no qualifying sale".
//     Both change what a caller stores for those inputs.
//   - v4: a listing typed as a house, a shop or land is refused with
//     ErrUnsupportedPropertyType. v3 answered it with the APARTMENT median,
//     which appraisal.PricePerM2 then blended into the house's price.
//   - v5: the refresh transform counts DISTINCT locals per mutation, as
//     dvf.FilterMutations does: an apartment repeated on one row per nature
//     de culture of its parcel is one apartment, not a two-flat bundle. The
//     embedded aggregate predates the rule and changes at its next refresh
//     (`gazetteer refresh --go-embed-update dvfagg`).
//   - v6: Result.DataThrough states the last month the aggregate covers,
//     and a Listing.AsOf before its end gets an empty Result: v5 answered
//     a 2000-01-01 valuation with 2023-2025 sales.
//   - v7: Vintage moves from 2024-12 to 2025-12 to match the embedded
//     2023-2025 aggregate, so embedded Result.DataThrough now reports
//     2025-12 and Listing.AsOf in 2025 gets an empty Result instead of
//     reading 2025 sales.
//   - v8: Paris/Lyon/Marseille parent commune codes (75056/69123/13055)
//     paired with an arrondissement postal code resolve via
//     communes.ResolveArrondissement instead of returning
//     ErrInsufficientInputs.
//   - v9: refreshes embedded 2023-2025 dvf_communes.fxt with the v5 distinct-
//     locals transform rule and the 2026-05-18 geo-dvf publication.
const Version = 9

// Result is the per-commune DVF price aggregate, in EUR/m², 3-year window.
// Built at refresh time from single-lot apartment sales; see transform.go.
type Result struct {
	// PriceMedianEURM2 / P25 / P75 are the dispersion of €/m² over all
	// single-lot apartment sales of the commune (P25≪P50≪P75 ⇒ bimodal).
	PriceMedianEURM2 float64 `json:"price_median_eur_m2"`
	PriceP25EURM2    float64 `json:"price_p25_eur_m2"`
	PriceP75EURM2    float64 `json:"price_p75_eur_m2"`
	// PriceMedianSmallEURM2 is the median €/m² restricted to 18–55 m²
	// (the figure to pair with a T1–T2 rent). Zero when n_small == 0.
	PriceMedianSmallEURM2 float64 `json:"price_median_small_eur_m2"`
	// N / NSmall are sample sizes (reliability).
	N      int    `json:"n"`
	NSmall int    `json:"n_small"`
	Dept   string `json:"department"`

	// DataThrough is the last month (YYYY-MM) whose sales the aggregate may
	// include (the window is the three DVF years ending there). A
	// Listing.AsOf before its end gets an empty Result.
	DataThrough string `json:"data_through,omitempty"`

	// Evidence is the reproducibility sidecar (json:"-"), per the uniform
	// Source contract. It records which commune INSEE produced the aggregate.
	Evidence Evidence `json:"-"`
}

// Evidence captures reproducibility metadata about the lookup.
type Evidence struct {
	// INSEE is the commune code that was looked up to produce this Result.
	INSEE string `json:"insee,omitempty"`
	// Note explains an empty Result that is not a commune without sales
	// (a valuation date the aggregate cannot answer for).
	Note string `json:"note,omitempty"`
}

// IsEmpty satisfies gazetteer.EmptyReporter: no sales ⇒ empty.
func (r *Result) IsEmpty() bool { return r == nil || r.N == 0 }

// Sample-size and dispersion tiers for the commune-median confidence. They
// mirror overview.PriceReliable: a thin or bimodal (P75/P25 ≥ 2) market is not
// trustworthy at face value.
const (
	priceHighN        = 50
	priceMediumN      = 15
	priceMaxIQRRatio  = 2.0
	priceEstimateName = "dvfagg_commune_median"
)

// PriceEstimate satisfies appraisal.PriceEstimator: it contributes the
// commune-wide median €/m² (over single-lot apartment sales, 3-year window) to
// appraisal.PricePerM2, from embedded data alone, without a network reading.
//
// It declares Dataset appraisal.DatasetDVF, as the live dvf Source does: both
// are cuts of the same DVF mutations, so the pair counts as ONE dataset
// against MinSources and cannot by itself lift the synthesis above Low. It
// corroborates nothing dvf did not already say; an independent estimator
// (a listings-based one) is what moves the confidence.
//
// Confidence tracks the sample size and dispersion: a large, tight commune
// (N≥50, P75/P25<2) is High; a solid one (N≥15) Medium; a thin or bimodal
// market Low. An empty aggregate returns a zero-value Low estimate — callers
// gate on IsEmpty first.
func (r *Result) PriceEstimate() appraisal.PriceEstimate {
	if r == nil {
		return appraisal.PriceEstimate{Method: priceEstimateName, Dataset: appraisal.DatasetDVF}
	}
	return appraisal.PriceEstimate{
		EurPerM2Cents: int64(math.Round(r.PriceMedianEURM2 * 100)),
		Confidence:    r.priceConfidence(),
		SampleSize:    r.N,
		Method:        priceEstimateName,
		Dataset:       appraisal.DatasetDVF,
	}
}

// priceConfidence maps sample size + dispersion to a confidence tier.
func (r *Result) priceConfidence() appraisal.Confidence {
	bimodal := r.PriceP25EURM2 > 0 && r.PriceP75EURM2/r.PriceP25EURM2 >= priceMaxIQRRatio
	switch {
	case r.N >= priceHighN && !bimodal:
		return appraisal.ConfidenceHigh
	case r.N >= priceMediumN:
		return appraisal.ConfidenceMedium
	default:
		return appraisal.ConfidenceLow
	}
}
