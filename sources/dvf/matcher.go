package dvf

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bpineau/gazetteer/helpers/proptype"
	"github.com/bpineau/gazetteer/helpers/stats"
)

// Confidence values stamped into Result.Confidence by PickConfidence.
// Stable wire-format strings — downstream consumers (appraisers,
// dashboards) compare against these without importing the package.
const (
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"
)

// Filtering thresholds.
const (
	TargetSampleSize = 30 // confidence high
	MinSampleSize    = 10 // explicit minimum

	// MinSampleSizeAddressRadius is the tighter floor for the
	// `address_radius` tier — a sub-commune disk pulls fewer
	// mutations than the commune-wide fan-out, so we lower the
	// MinSample bar a notch to make the tier publishable. Empirically
	// chosen so the tier clears in ≈89 % of probed Paris/IDF/Lyon
	// auctions while leaving the rural / industrial-geocode outliers
	// to fall back to the commune tier.
	MinSampleSizeAddressRadius = 12

	// MaxMutationsPerParcelle caps the number of mutations we keep per
	// distinct `id_parcelle` after the anti-anomaly filter pass. It is a
	// defensive guard against the "one tower with 30 same-floor resales"
	// anomaly that drags the local median toward a single building's
	// pricing. Applied globally inside FilterMutations so every tier
	// (commune, neighborhood, department, address_radius) benefits.
	MaxMutationsPerParcelle = 4

	// Plausibility bounds on a single kept sale. A row outside them is
	// dropped, never clamped, so a published statistic can sit ON a
	// bound but never past it.
	//
	// They are WIDER than the sibling bounds in sources/dvfagg, and
	// deliberately: this cohort is every BUILT local (apartment, house,
	// "Local commercial"), the one a per-address comparison needs, while
	// dvfagg aggregates APARTMENTS only. 1 000 m² is a manor, not a
	// flat; 100 EUR/m² is a rural house on its land, and an apartment at
	// that price is a mislabelled garage. The upper 50 000 EUR/m² covers
	// prime Paris, where the bundled dvfagg aggregate's richest commune
	// median is 17 000 and its richest p75 is 16 865 (Paris 6e), so the
	// cap bites only in the far tail of the deepest markets.
	SurfaceMinM2  = 9.0
	SurfaceMaxM2  = 1000.0
	PricePerM2Min = 100.0
	PricePerM2Max = 50000.0
	CutoffYears   = 5
)

// NatureMutationVente is the only nature_mutation value we accept by
// default — i.e. an ordinary resale of an existing dwelling, which is
// what MeilleursAgents and Pappersimmo measure street-level. Excluding
// the other DVF natures keeps the comparable cohort homogeneous:
//
//   - "Vente en l'état futur d'achèvement" (VEFA) is new-build sold off-plan
//     at developer pricing, typically 30-60 % above the local ancien — its
//     inclusion was the documented root cause of an apparent -20 %+ bias in
//     VEFA-heavy departments versus alternate street-level €/m² sources.
//   - "Adjudication" duplicates the population we are scoring (forced
//     auction sales) and creates a self-referencing feedback loop.
//   - "Vente terrain à bâtir" mixes raw land into a per-m²-of-bati metric.
//   - "Echange" has no monetary valeur_fonciere.
//   - "Expropriation" is administrative, not market.
const NatureMutationVente = "Vente"

// MapPropertyTypeToDVF maps our internal property_type enum to the
// DVF `type_local` value. Returns "" when the type is unsupported (the
// enricher should short-circuit with ErrUnsupportedPropertyType).
//
// `parking`/`mixed`/`other` deliberately return
// ""; `land` is also unsupported in v1 (DVF lacks a clean type_local
// for it).
func MapPropertyTypeToDVF(pt string) string {
	switch proptype.Normalize(pt) {
	case proptype.Apartment:
		return "Appartement"
	case proptype.House:
		return "Maison"
	case proptype.Commercial:
		return "Local industriel. commercial ou assimilé"
	default:
		return ""
	}
}

// Window is the date range a DVF cohort is drawn from: mutations dated
// before From or after To are out of the cohort. Both ends are inclusive,
// and a zero To means "no upper bound".
//
// The upper bound is what makes an as-of valuation honest. Listing.AsOf
// promises "the reference date for time-sensitive lookups (DVF window)", but
// a floor alone lets a query stamped as of mid-2022 answer with 2025 prices:
// on the packaged Paris 7e fixture, an AsOf of 2022-06-30 used to keep 60
// mutations dated after it and publish their 18 150 €/m² median.
type Window struct {
	From time.Time
	To   time.Time
}

// WindowEndingAt returns the CutoffYears-long window that ends at asOf — the
// window Source.Query runs, and the one a caller replaying an appraisal at a
// past date wants.
func WindowEndingAt(asOf time.Time) Window {
	return Window{From: asOf.AddDate(-CutoffYears, 0, 0), To: asOf}
}

// contains reports whether a mutation date falls in the window.
func (w Window) contains(d time.Time) bool {
	if d.Before(w.From) {
		return false
	}
	return w.To.IsZero() || !d.After(w.To)
}

// IsBuiltLocal reports whether a DVF `type_local` designates a BUILT local,
// i.e. one whose `surface_reelle_bati` is part of what the mutation's price
// bought: "Appartement", "Maison" and the "Local industriel. commercial ou
// assimilé" family. A "Dépendance" (cave, parking, box) is not one: DVF
// publishes no surface for it and its value is folded into the mutation's
// single `valeur_fonciere`, which is why a bundled parking inflates the €/m²
// of the flat it came with and nothing here can separate the two.
//
// The predicate is exported because it decides the per-m² cohort in both
// DVF-backed Sources (dvf and dvfagg), and the two used to spell it
// separately.
func IsBuiltLocal(typeLocal string) bool {
	t := strings.TrimSpace(typeLocal)
	return strings.EqualFold(t, "Appartement") ||
		strings.EqualFold(t, "Maison") ||
		strings.HasPrefix(t, "Local")
}

// localKey identifies the built local a row describes within its mutation.
//
// geo-dvf publishes one row per (local, nature de culture of its parcel), so a
// house whose parcel is part "sols", part "terrains d'agrément" comes back on
// two rows that repeat the same local: same parcel, type, surface, rooms and
// lot. Those rows are ONE local. A row with no parcel id cannot be matched to
// another and is its own local (the key is then unique to the row), which is
// the conservative reading: an unmatched pair stays a bundle and stays out.
func localKey(m Mutation, row int) string {
	if m.IDParcelle == "" {
		return fmt.Sprintf("row#%d", row)
	}
	pieces := -1
	if m.NombrePiecesPrinc != nil {
		pieces = *m.NombrePiecesPrinc
	}
	return fmt.Sprintf("%s|%s|%g|%d|%s", m.IDParcelle, strings.ToLower(strings.TrimSpace(m.TypeLocal)),
		m.Surface(), pieces, m.Lot1Numero)
}

// builtLocalsPerMutation counts the DISTINCT built locals each `id_mutation`
// carries (see localKey: a local repeated once per nature de culture counts
// once). Rows with an empty id cannot be grouped and are left out of the
// tally, so FilterMutations keeps them (see its godoc).
func builtLocalsPerMutation(in []Mutation) map[string]int {
	seen := make(map[string]struct{})
	n := make(map[string]int)
	for i, m := range in {
		if m.IDMutation == "" || !IsBuiltLocal(m.TypeLocal) {
			continue
		}
		k := m.IDMutation + "|" + localKey(m, i)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		n[m.IDMutation]++
	}
	return n
}

// FilterMutations applies the anti-anomaly criteria to the input
// mutations and returns those that survive. Keeps only entries whose
//   - NatureMutation == "Vente" (ordinary resales of existing dwellings;
//     VEFA neuf, adjudication, échange and terrain-à-bâtir are excluded
//     so the cohort stays comparable to the MA / Pappersimmo street-level
//     ancien-rue surfaces we cross-reference);
//   - TypeLocal matches target (case-insensitive);
//   - mutation carries EXACTLY ONE built local (see below);
//   - DateMutation falls inside window (see Window: the upper bound is what
//     keeps an as-of query from answering with prices from after its own
//     reference date);
//   - surface falls within [SurfaceMinM2, SurfaceMaxM2];
//   - price-per-m² is within [PricePerM2Min, PricePerM2Max].
//
// THE SINGLE-BUILT-LOCAL RULE. `valeur_fonciere` prices the whole MUTATION
// and geo-dvf repeats it verbatim on each of that mutation's rows. A sale
// bundling several lots therefore publishes the full price against each
// lot's own surface, and dividing one by the other yields a €/m² that is
// wrong by the ratio of the bundle to the lot. Measured on the packaged
// Paris 7e fixture: mutation 2024-1216400 sold two flats of 64 and 134 m²
// for 3 010 000 € and used to enter the median twice, at 47 031 and
// 22 463 €/m², where the transaction is 15 202 €/m². Keeping only the
// mutations that hold one built local is the same rule dvfagg's transform
// already applies (dvfagg.accumulate), so the two DVF-backed Sources now
// measure the same cohort.
//
// The locals are counted DISTINCT (localKey): geo-dvf publishes one row per
// nature de culture of the local's parcel, so a house on a part-"sols",
// part-"terrains d'agrément" parcel comes back twice, same parcel, surface,
// rooms and lot. Counting rows read every such house as a two-house bundle
// and dropped it (14 of 32 house sales kept on four live sections of
// 77284); counting locals keeps it, on ONE row, so it enters the median once.
//
// A bundled Dépendance does NOT disqualify a mutation: it has no published
// surface, and dropping every flat sold with a cave would gut the sample.
// Its value stays in the numerator, which biases the reading up by whatever
// the parking was worth. That residual is inherent to DVF.
//
// Rows with an empty `id_mutation` cannot be grouped and are kept, on the
// same "treat what cannot be grouped as its own unit" principle the
// per-parcelle cap uses.
//
// After the per-row filter pass a second pass caps the number of
// surviving mutations at MaxMutationsPerParcelle (4) per distinct
// `id_parcelle`. This protects every downstream tier (commune, …,
// address_radius) against the "one tower with 30 same-floor resales"
// anomaly that would otherwise drag the median toward one building's
// pricing. Mutations are kept in encounter order — the DVF API already
// biases newer-first so a stable first-N cap retains the freshest sales.
// Rows whose `id_parcelle` is empty (pre-2018 DVF rows are the typical
// case) are treated as their own unique parcelle, i.e. never grouped
// together by the cap.
func FilterMutations(in []Mutation, target string, window Window) []Mutation {
	built := builtLocalsPerMutation(in)
	// Few rows survive (5 135 of 69 351 on a Paris arrondissement): sizing
	// the output and the key set by the input would reserve the whole input.
	kept := make(map[string]struct{})
	out := []Mutation{} // never nil, as before: a caller may tell it from absent
	for i, m := range in {
		if m.NatureMutation != NatureMutationVente {
			continue
		}
		if !strings.EqualFold(m.TypeLocal, target) {
			continue
		}
		if built[m.IDMutation] > 1 {
			continue
		}
		// One row per local: the culture rows that repeat it must not enter
		// the median once each.
		if m.IDMutation != "" {
			k := m.IDMutation + "|" + localKey(m, i)
			if _, dup := kept[k]; dup {
				continue
			}
			kept[k] = struct{}{}
		}
		d, err := time.Parse("2006-01-02", m.DateMutation)
		if err != nil || !window.contains(d) {
			continue
		}
		s := m.Surface()
		if s < SurfaceMinM2 || s > SurfaceMaxM2 {
			continue
		}
		v := m.Valeur()
		if v <= 0 {
			continue
		}
		ppm := v / s
		if ppm < PricePerM2Min || ppm > PricePerM2Max {
			continue
		}
		out = append(out, m)
	}
	return capPerParcelle(out, MaxMutationsPerParcelle)
}

// capPerParcelle keeps at most `max` mutations per distinct
// `id_parcelle`. Empty `id_parcelle` rows are not grouped (each counts
// as a unique parcelle). Stable order: earlier rows are kept, later
// duplicates are dropped.
func capPerParcelle(in []Mutation, max int) []Mutation {
	if max <= 0 || len(in) == 0 {
		return in
	}
	seen := make(map[string]int, len(in))
	out := make([]Mutation, 0, len(in))
	for _, m := range in {
		if m.IDParcelle == "" {
			out = append(out, m)
			continue
		}
		if seen[m.IDParcelle] >= max {
			continue
		}
		seen[m.IDParcelle]++
		out = append(out, m)
	}
	return out
}

// CountUniqueParcelles returns the number of distinct `id_parcelle`
// values in the input mutation slice. Empty `id_parcelle` rows each
// count as one (consistent with the cap-per-parcelle semantics).
func CountUniqueParcelles(in []Mutation) int {
	if len(in) == 0 {
		return 0
	}
	seen := make(map[string]struct{}, len(in))
	uniq := 0
	for _, m := range in {
		if m.IDParcelle == "" {
			uniq++
			continue
		}
		if _, ok := seen[m.IDParcelle]; ok {
			continue
		}
		seen[m.IDParcelle] = struct{}{}
		uniq++
	}
	return uniq
}

// PerM2Quartiles returns (p25, median, p75) of price-per-m² over the
// filtered mutations, in **euros** (NOT cents). Values are 0 when the
// input is empty.
//
// Projects the Mutation slice down to a flat []float64 of price-per-m²
// values, then sorts in place and runs linear-interpolated percentiles
// (numpy "linear" semantics).
func PerM2Quartiles(in []Mutation) (p25, p50, p75 float64) {
	if len(in) == 0 {
		return 0, 0, 0
	}
	values := make([]float64, 0, len(in))
	for _, m := range in {
		s := m.Surface()
		v := m.Valeur()
		if s > 0 && v > 0 {
			values = append(values, v/s)
		}
	}
	return quartiles(values)
}

// quartiles returns (p25, median, p75) of the input float64 slice via
// stats.Percentile (numpy "linear" semantics — identical to the local
// percentile helper it replaced). The input is sorted in place.
// Returns (0, 0, 0) when empty.
func quartiles(values []float64) (p25, median, p75 float64) {
	if len(values) == 0 {
		return 0, 0, 0
	}
	sort.Float64s(values)
	return stats.Percentile(values, 0.25), stats.Percentile(values, 0.50), stats.Percentile(values, 0.75)
}

// isHighConfidenceLevel returns true for tiers whose granularity is
// tight enough to warrant the "high" promotion when the sample size
// crosses TargetSampleSize. Sub-commune and commune tiers qualify ;
// neighborhood / department fan-outs mix multiple INSEEs and therefore
// stay capped at "medium" regardless of sample count.
func isHighConfidenceLevel(level string) bool {
	return level == "commune" || level == "address_radius"
}

// PickConfidence implements the confidence-level rules:
//
//	high     : sample ≥ TargetSampleSize AND isHighConfidenceLevel(level)
//	medium   : sample ≥ MinSampleSize (otherwise)
//	low      : sample <  MinSampleSize
func PickConfidence(n int, level string) string {
	switch {
	case n >= TargetSampleSize && isHighConfidenceLevel(level):
		return ConfidenceHigh
	case n >= MinSampleSize:
		return ConfidenceMedium
	default:
		return ConfidenceLow
	}
}
