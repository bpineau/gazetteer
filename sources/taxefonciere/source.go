package taxefonciere

import (
	"context"
	"fmt"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/gazetteer"
)

// Name is the canonical Source identifier. Stable; used as the
// gazetteer.Dossier results key and the registry key.
const Name = "taxefonciere"

// sourceVersion bumps when the Source's internal logic changes.
//
// v1 combines the legacy per-m² ratio fallback with taxe_fonciere_v2
// (DGFiP taux votés + VLC proxy + TEOM breakdown). V2 runs first; V1
// only when V2 misses on both commune and département.
//
// v2: the V1 fallback no longer returns vl × surface as EstimatedEURPerYear.
// The V1 artifact holds a valeur locative tariff, a tax base before rate
// and abattement; the branch now reports that tariff in VLEURPerM2 with no
// estimate (IsEmpty, ConfidenceNone).
//
// v3: transformV2 no longer drops valid >100% voted TFPB rates (restoring
// 11360 at 101.13% and 11369 at 100.83% in the embedded V2 table and updating
// dept 11's median); LookupV2 falls back to the department median TFPB
// (ConfidenceMedium, keeping the commune's TEOM if present) whenever a row has
// TFPBPct <= 0 (absent rate) instead of returning 0 EUR/year at ConfidenceHigh;
// transformV1 and the embedded V1 table now key DeptFallback with deptFromInsee
// (2A/2B, 971..976) to match LookupV1.
const sourceVersion = 3

// Version exposes sourceVersion so callers that wrap the Source can
// mirror it without reaching into the package internals.
const Version = sourceVersion

// Options configures a taxefonciere Source.
type Options struct {
	// Index overrides the lazily-loaded singleton. Tests inject a stub
	// here; production callers leave it nil.
	Index *Index

	// DataDir is the gazetteer data directory. When set, refreshed copies
	// of the processed artifacts found there take precedence over the
	// embedded ones. Empty means "embedded only". Wired by the factory.
	DataDir string
}

// Source implements gazetteer.Source for the taxe foncière estimator
// using the DGFiP voted TFPB/TEOM rates (V2) with a legacy per-m²
// ratio fallback (V1). Use NewSource to construct.
type Source struct {
	opts Options
}

// NewSource builds a taxefonciere Source. Zero-valued Options is fine.
func NewSource(opts Options) *Source {
	return &Source{opts: opts}
}

// Name implements gazetteer.Source.
func (s *Source) Name() string { return Name }

// Version implements gazetteer.Source.
func (s *Source) Version() int { return sourceVersion }

// Datasets implements gazetteer.DatasetProvider, exposing both embedded
// extracts (V1 ratios + V2 voted rates) to the dataset refresh tooling.
func (s *Source) Datasets() []dataset.Set { return []dataset.Set{setV1, setV2} }

// Query implements gazetteer.Source. Pipeline:
//
//  1. Require Listing.INSEE (5-digit) and Listing.SurfaceM2 > 0;
//     emit gazetteer.ErrInsufficientInputs otherwise.
//  2. Try V2 first: TFPB & TEOM × VLC tariff × surface × abattement.
//     Commune hit → ConfidenceHigh; dept fallback → ConfidenceMedium.
//  3. When V2 has no signal at all (commune + dept both missing), try
//     V1: per-m² ratio × surface. Commune hit → ConfidenceMedium;
//     dept fallback → ConfidenceLow.
//  4. When neither V1 nor V2 has any signal: return a result with
//     IsEmpty()==true and ConfidenceNone.
//
// Property type is not consulted - the TF estimate applies to the
// habitable surface regardless of apartment vs house. Callers that
// care can filter via Listing.PropertyType themselves.
func (s *Source) Query(ctx context.Context, l gazetteer.Listing) (any, error) {
	insee := strings.TrimSpace(l.INSEE)
	if insee == "" {
		return nil, fmt.Errorf("taxefonciere: %w: listing.INSEE required", gazetteer.ErrInsufficientInputs)
	}
	surface := 0.0
	if l.SurfaceM2 != nil {
		surface = *l.SurfaceM2
	}
	if surface <= 0 {
		return nil, fmt.Errorf("taxefonciere: %w: surface_m2 required", gazetteer.ErrInsufficientInputs)
	}

	idx := s.opts.Index
	if idx == nil {
		loaded, err := Load(s.opts.DataDir)
		if err != nil {
			return nil, fmt.Errorf("taxefonciere: %w: load dataset: %w", gazetteer.ErrUpstreamPermanent, err)
		}
		idx = loaded
	}

	ev := Evidence{
		INSEE:         insee,
		SurfaceM2:     surface,
		VLCAbattement: idx.V2.Meta.VLCAbattement,
		V2DataYear:    idx.V2.Meta.DataYear,
	}

	// V2 first.
	if entry, fb, ok := idx.V2.LookupV2(insee); ok {
		vlc := idx.V2.Meta.VLCTariffEURPerM2
		abat := idx.V2.Meta.VLCAbattement
		base := vlc * surface * abat
		tfpb := entry.TFPBPct / 100.0 * base
		teom := entry.TEOMPct / 100.0 * base
		conf := ConfidenceHigh
		path := "v2_commune"
		if fb {
			conf = ConfidenceMedium
			path = "v2_dept"
		}
		ev.PathUsed = path
		return &Result{
			EstimatedEURPerYear: tfpb,
			TEOMEURPerYear:      teom,
			TauxTFPBApplied:     entry.TFPBPct,
			TauxTEOMApplied:     entry.TEOMPct,
			VLEURPerM2:          vlc,
			UsedDeptFallback:    fb,
			Confidence:          conf,
			Evidence:            ev,
		}, nil
	}

	// V2 missed completely. V1 carries the per-m² valeur locative
	// cadastrale only, a tax BASE: without a voted rate there is no tax to
	// compute (vl × surface is the base, not the bill, and would read about
	// three times too high). Report the tariff for reference, no estimate.
	if vl, fb, ok := idx.V1.LookupV1(insee); ok {
		path := "v1_commune"
		if fb {
			path = "v1_dept"
		}
		ev.PathUsed = path
		return &Result{
			VLEURPerM2:       vl,
			UsedDeptFallback: fb,
			UsedV1Fallback:   true,
			Confidence:       ConfidenceNone,
			Evidence:         ev,
		}, nil
	}

	// Neither V1 nor V2 has any data. Emit a none-confidence result.
	return &Result{
		UsedV1Fallback: true,
		Confidence:     ConfidenceNone,
		Evidence:       ev,
	}, nil
}

// Query is the atomic helper for callers who don't want the builder.
// The error is non-nil only when the Source failed; a successful but
// empty response still returns a non-nil *Result with IsEmpty() == true.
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
