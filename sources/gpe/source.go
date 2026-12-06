package gpe

import (
	"context"
	"fmt"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/banx"
)

// Name is the canonical Source identifier.
const Name = "gpe"

// sourceVersion bumps when the Source's internal logic changes.
//
// History:
//   - v1: returns the nearest future Grand Paris Express station + line +
//     distance, plus station counts within 1.5 km / 3 km.
//   - v2: a (0, 0) coordinate is the "unset" sentinel, not Null Island.
//     v1 measured from it and answered "no station nearby" with an empty
//     Result, so a listing whose coordinates never resolved was recorded
//     as having no future transit. Those rows must be re-derived.
//   - v3: coordinates coarser than MinCoordPrecision are refused. A commune
//     centre measured the distance to the next station from the mairie.
//   - v4: switches upstream from the retired smartidf SGP URL (404) to the
//     official IDFM projets_arrets_idf dataset (lines 15/16/17/18, 60 future
//     stations; drops the 9 already-opened line 14 extension stations).
const sourceVersion = 4

// MinCoordPrecision is the coarsest geocoder granularity this Source measures
// a station distance from: a street centroid is within the counts' 1.5 km /
// 3 km tolerance, a commune or locality centre is not.
const MinCoordPrecision = banx.PrecisionStreet

// Version exposes sourceVersion so callers can mirror it.
const Version = sourceVersion

// Options configures a gpe Source.
type Options struct {
	// Index overrides the lazily-loaded singleton. Tests inject a stub.
	Index *Index

	// DataDir is the gazetteer data directory. When set, a refreshed copy of
	// the processed artifact found there takes precedence over the embedded
	// one. Empty means "embedded only". Wired by the factory.
	DataDir string
}

// Source implements gazetteer.Source for the Grand Paris Express future
// station catalog. Use NewSource to construct.
type Source struct {
	opts Options
}

// NewSource builds a gpe Source. Zero-valued Options is fine.
func NewSource(opts Options) *Source { return &Source{opts: opts} }

// Name implements gazetteer.Source.
func (s *Source) Name() string { return Name }

// Version implements gazetteer.Source.
func (s *Source) Version() int { return sourceVersion }

// Datasets implements gazetteer.DatasetProvider.
func (s *Source) Datasets() []dataset.Set { return []dataset.Set{set} }

// Query implements gazetteer.Source. Pipeline:
//
//  1. Require listing coordinates (Listing.Coords, so the (0, 0) null-island
//     sentinel counts as absent). Without them the Source emits
//     gazetteer.ErrInsufficientInputs.
//  2. Find the nearest future GPE station + the counts within 1.5 km / 3 km.
//  3. Return (*Result, nil). No station within MaxRelevantMeters → IsEmpty().
//
// Property type is irrelevant.
func (s *Source) Query(ctx context.Context, l gazetteer.Listing) (any, error) {
	lat, lon, ok := l.Coords()
	if !ok {
		return nil, fmt.Errorf("gpe: %w: listing coordinates required", gazetteer.ErrInsufficientInputs)
	}
	if l.CoordPrecision.CoarserThan(MinCoordPrecision) {
		return nil, fmt.Errorf("gpe: %w: %w: listing coordinates are %q, where %q or finer is required",
			gazetteer.ErrInsufficientInputs, banx.ErrCoarseMatch, l.CoordPrecision, MinCoordPrecision)
	}

	idx := s.opts.Index
	if idx == nil {
		loaded, err := Load(s.opts.DataDir)
		if err != nil {
			return nil, fmt.Errorf("gpe: %w: load dataset: %w", gazetteer.ErrUpstreamPermanent, err)
		}
		idx = loaded
	}

	ev := Evidence{Lat: lat, Lon: lon, StationCount: idx.Count()}
	st, within1500, within3000, ok := idx.nearest(lat, lon)
	if !ok {
		return &Result{Within1500m: within1500, Within3000m: within3000, Confidence: ConfidenceNone, Evidence: ev}, nil
	}
	station := st
	return &Result{
		Nearest:     &station,
		Within1500m: within1500,
		Within3000m: within3000,
		Confidence:  ConfidenceHigh,
		Evidence:    ev,
	}, nil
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
