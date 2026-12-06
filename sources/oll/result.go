package oll

import (
	"fmt"
	"math"

	"github.com/bpineau/gazetteer/appraisal"
)

// Confidence values returned in Result.Confidence. Stable strings so downstream
// consumers can match on them without importing this package. Confidence tracks
// the cell's sample size (nombre_observations).
const (
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"
	ConfidenceNone   = ""
)

// Result is the typed payload returned by Source.Query: the observed market
// rent for the listing's OLL zone and rooms bucket.
//
// Envelope-only fields are the framework's responsibility (see gazetteer.Result).
type Result struct {
	// ObservedMedianEURPerM2 is the observed median rent, €/m²/month, HORS
	// CHARGES (OLL's headline indicator is the loyer de base hors charges;
	// see RentEstimate for why this matches encadrement). Zero when no cell
	// matched. When Evidence.MultiZone is true (commune spanning multiple OLL
	// zones queried without a matching IRIS), this is an IRIS-weighted average
	// of the covered zones' medians - a proxy, not a true commune-wide median.
	ObservedMedianEURPerM2 float64 `json:"observed_median_eur_per_m2"`

	// ObservedRecentMedianEURPerM2 is the "emménagés récents" (leases signed <1
	// an ago) median €/m²/month HC - the relet level a landlord actually re-lets
	// at, above the all-tenancies median (which is dragged down by long-standing
	// under-indexed leases). Observed where OLL publishes a relet cell, else
	// derived from the zone/agglo relet-to-all ratio (see parseRents). Zero when
	// no relet signal is available. RentEstimate prefers this over the
	// all-tenancies median. When Evidence.MultiZone is true, this is an
	// IRIS-weighted average of the covered zones' relet medians - a proxy, not
	// a true commune-wide median.
	ObservedRecentMedianEURPerM2 float64 `json:"observed_recent_median_eur_per_m2,omitempty"`

	// ObservedQ1EURPerM2 / ObservedQ3EURPerM2 are the first and third quartiles
	// of the same cell (€/m²/month HC) - the inter-quartile band around the
	// median. When Evidence.MultiZone is true, these are IRIS-weighted averages
	// of the covered zones' quartiles, not true commune-wide quartiles.
	ObservedQ1EURPerM2 float64 `json:"observed_q1_eur_per_m2,omitempty"`
	ObservedQ3EURPerM2 float64 `json:"observed_q3_eur_per_m2,omitempty"`

	// AvgSurfaceM2 is the mean surface (m²) of the dwellings in the cell -
	// useful to sanity-check the rooms bucket. Zero when unknown. When
	// Evidence.MultiZone is true, this is the IRIS-weighted average across the
	// covered zones.
	AvgSurfaceM2 float64 `json:"avg_surface_m2,omitempty"`

	// SampleSize is the number of observed leases behind the cell
	// (nombre_observations). When Evidence.MultiZone is true, this is the sum
	// of observations across the contributing zones. Drives Confidence.
	SampleSize int `json:"sample_size"`

	// Zone is the OLL zone label the listing resolved to ("Zone 5"). Empty when
	// no match.
	Zone string `json:"zone,omitempty"`

	// Agglo is the human-readable observatory perimeter name. Empty when no match.
	Agglo string `json:"agglo,omitempty"`

	// Pieces is the rooms bucket used (1..4; 4 means "4 et plus"). 0 means the
	// zone-level all-sizes aggregate was used (the listing had no room count, or
	// its bucket had no observed cell).
	Pieces int `json:"pieces,omitempty"`

	// Confidence is "high"/"medium"/"low" by sample size on a match,
	// empty otherwise.
	Confidence string `json:"confidence,omitempty"`

	// Evidence captures reproducibility metadata. Sidecar - not wire data.
	Evidence Evidence `json:"-"`
}

// Evidence captures reproducibility metadata about the query that produced a
// Result. Sidecar - travels in-process from Source.Query to the consumer.
type Evidence struct {
	// INSEE is the commune code the Source resolved.
	INSEE string `json:"insee,omitempty"`

	// IRIS is the 9-digit IRIS code used to pick the zone within a multi-zone
	// commune, when supplied and matched.
	IRIS string `json:"iris,omitempty"`

	// AggloCode is the OLL agglomeration code (e.g. "L7502").
	AggloCode string `json:"agglo_code,omitempty"`

	// ZoneID is the resolved zone number inside the agglomeration (e.g. "5"),
	// or empty when a multi-zone weighted average was computed without an IRIS.
	ZoneID string `json:"zone_id,omitempty"`

	// MultiZone is true when the commune spans multiple OLL zones and no
	// matching Listing.IRIS was available, so the Result is an IRIS-weighted
	// average of the commune's covered zones with lowered confidence.
	MultiZone bool `json:"multi_zone,omitempty"`

	// MultiZoneIDs lists all OLL zone IDs spanning the commune when MultiZone
	// is true (e.g. ["1", "2", "3"] for Tours).
	MultiZoneIDs []string `json:"multi_zone_ids,omitempty"`

	// MultiZoneWeights maps each contributing zone ID to its normalized weight
	// (in (0, 1], summing to 1) when MultiZone is true. Weights are proportional
	// to the commune's IRIS row count in each zone that has a cell for the
	// resolved rooms bucket.
	MultiZoneWeights map[string]float64 `json:"multi_zone_weights,omitempty"`

	// Note carries a human-readable explanation when a fallback was applied.
	Note string `json:"note,omitempty"`

	// Year is the observatory vintage the snapshot carries.
	Year int `json:"year,omitempty"`
}

// IsEmpty satisfies gazetteer.EmptyReporter: true when no OLL cell matched the
// listing (outside the covered perimeter, or no observed rent for the bucket).
func (r *Result) IsEmpty() bool {
	return r == nil || r.ObservedMedianEURPerM2 <= 0
}

// RentEstimate satisfies appraisal.RentEstimator. OLL is an observed market
// rent (not a legal cap), so it carries no Bracket - it contributes a
// representative market reading to the consolidated synthesis.
//
// Basis: OLL publishes the median rent HORS CHARGES per m² of habitable surface
// (the OLL methodology's headline indicator), the same basis as encadrement
// (loyer de référence HC) and as carteloyers once it applies its CC→HC factor -
// so the three blend into appraisal.RentValue on a single hors-charges basis.
// It prefers the relet ("emménagés récents") median when available - the level
// a landlord re-lets at, which is what an investor sizing a new lease cares
// about - and falls back to the all-tenancies median otherwise.
func (r *Result) RentEstimate() appraisal.RentEstimate {
	if r == nil || r.ObservedMedianEURPerM2 <= 0 {
		return appraisal.RentEstimate{}
	}
	median := r.ObservedMedianEURPerM2
	basis := "all"
	if r.ObservedRecentMedianEURPerM2 > 0 {
		median = r.ObservedRecentMedianEURPerM2
		basis = "relet"
	}
	scope := "z" + r.Evidence.ZoneID
	if r.Evidence.MultiZone || r.Evidence.ZoneID == "" {
		scope = "zones"
	}
	return appraisal.RentEstimate{
		EurPerM2Cents: int64(math.Round(median * 100)),
		Confidence:    appraisal.ParseConfidence(r.Confidence),
		Method:        fmt.Sprintf("oll_%s_%s_p%d_%s", r.Evidence.AggloCode, scope, r.Pieces, basis),
	}
}

// lowerConfidence downgrades a confidence tier by one step (used when a
// multi-zone commune is blended across its covered zones without an IRIS).
func lowerConfidence(c string) string {
	switch c {
	case ConfidenceHigh:
		return ConfidenceMedium
	case ConfidenceMedium:
		return ConfidenceLow
	default:
		return c
	}
}

// confidenceForN maps a sample size to a confidence tier. The thresholds match
// the OLL methodology's rule of thumb for cell reliability.
func confidenceForN(n int) string {
	switch {
	case n >= 50:
		return ConfidenceHigh
	case n >= 20:
		return ConfidenceMedium
	default:
		return ConfidenceLow
	}
}
