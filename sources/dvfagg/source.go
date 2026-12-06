package dvfagg

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/communes"
	"github.com/bpineau/gazetteer/helpers/proptype"
)

// Options configures a dvfagg Source. Zero value is usable (embedded only).
type Options struct {
	// DataDir lets refreshed copies in the datadir override the embedded CSV.
	DataDir string
	// Index overrides Load when non-nil; tests inject a stub to avoid the
	// embedded singleton and the sync.Once cache.
	Index *Index
}

// Source implements gazetteer.Source + gazetteer.DatasetProvider for the
// offline per-commune DVF aggregate.
type Source struct{ opts Options }

// NewSource builds a dvfagg Source. Zero-valued Options is fine.
func NewSource(opts Options) *Source { return &Source{opts: opts} }

// Name implements gazetteer.Source.
func (s *Source) Name() string { return Name }

// Version implements gazetteer.Source.
func (s *Source) Version() int { return Version }

// Datasets implements gazetteer.DatasetProvider (refresh tooling).
func (s *Source) Datasets() []dataset.Set { return []dataset.Set{theSet} }

// Query implements gazetteer.Source: returns the commune aggregate for the
// listing's INSEE. Without an INSEE it emits gazetteer.ErrInsufficientInputs;
// a present-but-unmatched commune surfaces as IsEmpty() (no qualifying sale).
// A listing typed as anything but an apartment (house, commercial, land...)
// emits gazetteer.ErrUnsupportedPropertyType: the aggregate is cut from
// apartment sales only. An unset PropertyType reads as an apartment.
//
// A Paris / Lyon / Marseille PARENT code (75056, 69123, 13055) also emits
// ErrInsufficientInputs rather than an empty Result. geo-dvf keys those three
// communes by arrondissement only, so the parent code matches no row - and
// answering "no qualifying sale in Paris" for the country's deepest market is
// the kind of wrong that gets believed. communes.ResolveINSEE("Paris",
// "75000") returns exactly that parent code, so the case is reachable from
// ordinary inputs; the caller's fix is to pass the arrondissement.
//
// A Listing.AsOf before the end of the aggregate's data (Result.DataThrough)
// yields an empty Result: the aggregate cannot be cut at a date, and a
// valuation dated in the past must not be priced with sales that followed it.
func (s *Source) Query(_ context.Context, l gazetteer.Listing) (any, error) {
	// The aggregate is an APARTMENT median: a house or a shop answered with
	// it would hand appraisal.PricePerM2 the flats' price as a reading of
	// theirs. An unknown type keeps the documented apartment default.
	if pt := proptype.Normalize(string(l.PropertyType)); pt.IsKnown() && pt != proptype.Apartment {
		return nil, fmt.Errorf("dvfagg: %w: %q (the aggregate covers apartments only)",
			gazetteer.ErrUnsupportedPropertyType, l.PropertyType)
	}
	insee := strings.TrimSpace(l.INSEE)
	if insee == "" {
		return nil, fmt.Errorf("dvfagg: %w: listing.INSEE required", gazetteer.ErrInsufficientInputs)
	}
	resolved, ok := communes.ResolveArrondissement(insee, l.Zip)
	if !ok {
		return nil, fmt.Errorf("dvfagg: %w: %s is a Paris/Lyon/Marseille parent commune, which geo-dvf keys by arrondissement only; pass the arrondissement INSEE or postal code",
			gazetteer.ErrInsufficientInputs, insee)
	}
	insee = resolved
	idx := s.opts.Index
	if idx == nil {
		loaded, err := Load(s.opts.DataDir)
		if err != nil {
			return nil, fmt.Errorf("dvfagg: %w: load dataset: %w", gazetteer.ErrUpstreamPermanent, err)
		}
		idx = loaded
	}
	through := idx.DataThrough()
	if end, ok := monthEnd(through); ok && !l.AsOf.IsZero() && l.AsOf.Before(end) {
		// The aggregate pools every sale up to its last month: read for an
		// earlier valuation date it would price the past with later sales.
		// There is no dated slice to fall back on, so there is no answer.
		return &Result{DataThrough: through, Evidence: Evidence{
			INSEE: insee,
			Note: fmt.Sprintf("the aggregate includes sales through %s, after the valuation date %s; it has no reading as of that date",
				through, l.AsOf.Format(time.DateOnly)),
		}}, nil
	}
	r, _ := idx.Lookup(insee)
	r.DataThrough = through
	r.Evidence = Evidence{INSEE: insee}
	return &r, nil
}

// Query is the atomic helper for callers who don't want the builder. The error
// is non-nil only when the Source failed; a successful but empty response still
// returns a non-nil *Result with IsEmpty() == true.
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

// monthEnd returns the first instant after the month ym ("YYYY-MM"), in UTC.
func monthEnd(ym string) (time.Time, bool) {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return time.Time{}, false
	}
	return t.AddDate(0, 1, 0), true
}
