package oll

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/gazetteer"
)

// Name is the canonical Source identifier. Stable; used as the
// gazetteer.Dossier results key and the registry key.
const Name = "oll"

// sourceVersion bumps when the Source's internal logic changes. Callers gate
// cache invalidation on it.
//
// v2 adds the relet ("emménagés récents", <1 an) median alongside the
// all-tenancies median and makes RentEstimate prefer it - the artifact gains a
// relet_median field, so a v1 datadir cache must be superseded.
//
// v3 refuses a house (ErrUnsupportedPropertyType). The cells are apartment
// rents, and v2 answered a house with them, which appraisal.RentValue then
// blended into the house's rent next to carteloyers' house typology.
//
// v4 refreshes 11 agglomerations from the 2024 survey to the 2025 survey,
// filters out Zone_complementaire sub-partitions when building the agglo-wide
// relet/all ratio donor (which shifts observed_recent_median_eur_per_m2 by
// -0.98% to -3.48% on 110 mono-zone communes in Alpes-Maritimes and Nancy
// while keeping all observed medians unchanged), and fixes multi-zone communes:
// when Listing.IRIS is present and matches an IRIS in the observatory zonage,
// its exact zone is used; otherwise a multi-zone commune computes an
// IRIS-weighted average over only the zones it covers (with weights
// renormalized across zones carrying the requested rooms bucket, lowered
// confidence, and Evidence.MultiZone / MultiZoneIDs / MultiZoneWeights
// populated) instead of picking an arbitrary zone from the first CSV row.
const sourceVersion = 4

// Version exposes sourceVersion so callers that wrap the Source can mirror it.
const Version = sourceVersion

// Options configures an oll Source. The zero value is usable.
type Options struct {
	// Index overrides the lazily-loaded singleton. Tests inject a stub here;
	// production callers leave it nil.
	Index *Index

	// DataDir is the gazetteer data directory. A refreshed copy found there
	// overrides the embedded snapshot. Empty means embedded-only.
	DataDir string
}

// Source implements gazetteer.Source for the OLL observed-rent enricher. Use
// NewSource to construct.
type Source struct {
	opts Options
}

// NewSource builds an oll Source. Zero-valued Options is fine.
func NewSource(opts Options) *Source { return &Source{opts: opts} }

// Name implements gazetteer.Source.
func (s *Source) Name() string { return Name }

// Version implements gazetteer.Source.
func (s *Source) Version() int { return sourceVersion }

// Datasets implements gazetteer.DatasetProvider.
func (s *Source) Datasets() []dataset.Set { return []dataset.Set{set} }

// Query implements gazetteer.Source. It resolves the listing's commune to its
// OLL zone and returns the observed median rent for the rooms bucket.
//
// Error mapping:
//   - Non-residential property type → gazetteer.ErrUnsupportedPropertyType.
//   - Missing INSEE → gazetteer.ErrInsufficientInputs (the answer is
//     commune-specific).
//   - Commune outside the covered perimeter → a non-nil *Result with
//     IsEmpty() == true (StatusOKEmpty).
//
// Rooms are optional: with a room count the Source returns the matching bucket;
// without one (or when that bucket has no observed cell) it falls back to the
// zone-level all-sizes median (Result.Pieces == 0), so OLL still contributes a
// market reading rather than dropping out of the consolidated synthesis.
func (s *Source) Query(ctx context.Context, l gazetteer.Listing) (any, error) {
	logger := gazetteer.LoggerFrom(ctx).With(slog.String("source", Name))

	if !residential(string(l.PropertyType)) {
		return nil, fmt.Errorf("oll: %w: %q", gazetteer.ErrUnsupportedPropertyType, l.PropertyType)
	}
	insee := strings.TrimSpace(l.INSEE)
	if insee == "" {
		return nil, fmt.Errorf("oll: %w: missing insee", gazetteer.ErrInsufficientInputs)
	}
	pieces := 0 // 0 = the zone-level all-sizes aggregate (used when rooms unknown)
	if l.Rooms != nil && *l.Rooms > 0 {
		pieces = clampPieces(*l.Rooms)
	}

	idx := s.opts.Index
	if idx == nil {
		loaded, err := Load(s.opts.DataDir)
		if err != nil {
			return nil, fmt.Errorf("oll: %w: load dataset: %w", gazetteer.ErrUpstreamPermanent, err)
		}
		idx = loaded
	}

	iris := strings.TrimSpace(l.IRIS)
	ref, cell, ok := idx.LookupWithIRIS(insee, iris, pieces)
	if !ok && pieces != 0 {
		// No observed cell for this rooms bucket -> fall back to the all-sizes
		// median at the same granularity (IRIS zone, commune zone, or weighted
		// multi-zone blend).
		ref, cell, ok = idx.LookupWithIRIS(insee, iris, 0)
		pieces = 0
	}
	ev := Evidence{
		INSEE:     insee,
		AggloCode: ref.agglo,
		ZoneID:    ref.zone,
		Year:      ref.year,
	}
	if ref.fromIRIS {
		ev.IRIS = iris
	}
	multiFallback := len(ref.multiZones) > 0 && !ref.fromIRIS
	if multiFallback {
		ev.ZoneID = ""
		ev.MultiZone = true
		ev.MultiZoneIDs = append([]string(nil), ref.multiZones...)
		ev.MultiZoneWeights = maps.Clone(ref.usedWeights)
		ev.Note = "multi-zone commune without IRIS; IRIS-weighted average of covered zone cells (weighted average of zone medians, not a true commune median)"
	}
	if !ok {
		// Commune outside the perimeter (ref empty) or no observed cell at all.
		return &Result{Evidence: ev}, nil
	}

	conf := confidenceForN(cell.N)
	zoneLabel := ref.label
	if multiFallback {
		conf = lowerConfidence(conf)
		zoneLabel = ""
	}
	logger.Debug("oll.hit", slog.String("zone", zoneLabel), slog.Int("pieces", pieces), slog.Int("n", cell.N), slog.Bool("multi_zone_fallback", multiFallback))
	return &Result{
		ObservedMedianEURPerM2:       cell.MedianEURPerM2,
		ObservedRecentMedianEURPerM2: cell.ReletMedianEURPerM2,
		ObservedQ1EURPerM2:           cell.Q1EURPerM2,
		ObservedQ3EURPerM2:           cell.Q3EURPerM2,
		AvgSurfaceM2:                 cell.SurfaceM2,
		SampleSize:                   cell.N,
		Zone:                         zoneLabel,
		Agglo:                        ref.name,
		Pieces:                       pieces,
		Confidence:                   conf,
		Evidence:                     ev,
	}, nil
}

// residential accepts apartments only. The embedded cells are the OLL
// "Appartement" cohort (the transform keeps nothing else), and the lookup is
// by commune and rooms, so a house would be answered with the flats' rent per
// m2, not left unmatched. Everything else is out of scope.
func residential(pt string) bool {
	switch strings.ToLower(strings.TrimSpace(pt)) {
	case "apartment", "flat", "appartement":
		return true
	default:
		return false
	}
}

// clampPieces bounds a rooms count to the [1, 4] OLL buckets (4 = "4 et plus").
func clampPieces(rooms int) int {
	if rooms < 1 {
		return 1
	}
	if rooms > 4 {
		return 4
	}
	return rooms
}

// Query is the atomic helper for callers who don't want the builder.
func Query(ctx context.Context, opts Options, l gazetteer.Listing) (*Result, error) {
	return gazetteer.QueryTyped[*Result](ctx, NewSource(opts), l)
}

// QueryResult is Query with the package's typed Result - for callers
// holding a constructed Source instance. Equivalent to the package-level
// Query helper without rebuilding the Source per call.
func (s *Source) QueryResult(ctx context.Context, l gazetteer.Listing) (*Result, error) {
	return gazetteer.QueryTyped[*Result](ctx, s, l)
}

func init() {
	gazetteer.Register(Name, func() any { return &Result{} })
}
