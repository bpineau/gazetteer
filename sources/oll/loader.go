package oll

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"math"

	"github.com/bpineau/gazetteer/dataset"
)

//go:embed data/oll.json
var embedFS embed.FS

// set binds the embedded snapshot to its upstream per-agglo archives (one raw
// per OLL agglomeration) so the datadir override and refresh tooling operate on
// it.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     embedFS,
	Processed: dataset.File{Name: "oll.json"},
	Raw:       aggloRawFiles(),
	Transform: transform,
	Validate:  validate,
	// Full-year 2025 observatory survey (13/18 agglos at 2025; Lyon, Lille,
	// Grenoble, Alpes-Maritimes and Clermont-Ferrand still at 2024). OLL
	// republishes each agglo annually.
	Vintage:               "2025-12",
	ExpectedCadenceMonths: 12,
}

// aggloRawFiles lists one raw archive per configured agglomeration.
func aggloRawFiles() []dataset.File {
	out := make([]dataset.File, 0, len(aggloSpecs))
	for _, s := range aggloSpecs {
		out = append(out, dataset.File{Name: s.rawName(), URL: s.url()})
	}
	return out
}

// processed is the embedded artifact: one entry per OLL agglomeration covered.
type processed struct {
	Agglos []aggloData `json:"agglos"`
}

// aggloData is one observatory perimeter: its commune/IRIS->zone maps and its
// observed zone rent cells.
type aggloData struct {
	Code      string        `json:"code"`
	Name      string        `json:"name"`
	Year      int           `json:"year"`
	Zones     []zoneRow     `json:"zones"`
	IRISZones []irisZoneRow `json:"iris_zones,omitempty"`
	Rents     []rentRow     `json:"rents"`
}

// zoneRow maps one commune to its OLL zone within the agglomeration. When a
// commune spans multiple zones, Zone is empty and MultiZones lists all zones
// covering it (addresses then resolve via IRISZones when Listing.IRIS is set,
// or blend the covered zones weighted by the commune's IRIS count per zone).
type zoneRow struct {
	INSEE      string   `json:"insee"`
	Zone       string   `json:"zone,omitempty"`
	Label      string   `json:"label,omitempty"`
	MultiZones []string `json:"multi_zones,omitempty"`
}

// irisZoneRow maps one 9-digit IRIS inside a multi-zone commune to its exact
// OLL zone.
type irisZoneRow struct {
	IRIS  string `json:"iris"`
	Zone  string `json:"zone"`
	Label string `json:"label,omitempty"`
}

// rentRow is one observed-rent cell: median/quartile €/m²/month for a
// (zone, rooms) bucket, with the sample size.
type rentRow struct {
	Zone           string  `json:"zone"`
	Pieces         int     `json:"pieces"`
	OpenEnded      bool    `json:"open_ended"`
	MedianEURPerM2 float64 `json:"median_eur_per_m2"`
	// ReletMedianEURPerM2 is the "emménagés récents" (< 1 an) median €/m²/month
	// HC - the level a landlord re-lets at. Observed when the cell publishes a
	// relet median, else derived from the zone/agglo relet-to-all ratio (see
	// parseRents). Zero when no relet signal is available for the cell.
	ReletMedianEURPerM2 float64 `json:"relet_median_eur_per_m2,omitempty"`
	Q1EURPerM2          float64 `json:"q1_eur_per_m2,omitempty"`
	Q3EURPerM2          float64 `json:"q3_eur_per_m2,omitempty"`
	SurfaceM2           float64 `json:"surface_m2,omitempty"`
	N                   int     `json:"n"`
}

// zoneRef is the resolved (agglo, zone) a commune or IRIS belongs to.
type zoneRef struct {
	agglo       string
	name        string
	zone        string
	label       string
	year        int
	multiZones  []string
	zoneWeights map[string]int     // multi-zone only: IRIS count per zone for this commune
	usedWeights map[string]float64 // multi-zone lookup output: renormalized weights of contributing zones
	fromIRIS    bool
}

// Index is the in-memory lookup built from the processed artifact.
type Index struct {
	inseeZone map[string]zoneRef // insee -> agglo+zone (or multi-zone marker)
	irisZone  map[string]zoneRef // 9-digit iris -> exact agglo+zone
	rents     map[string]rentRow // "agglo|zone|pieces" -> cell
}

func rentKey(agglo, zone string, pieces int) string {
	return fmt.Sprintf("%s|%s|%d", agglo, zone, pieces)
}

// Lookup resolves a commune + rooms bucket to its observed-rent cell (without
// an IRIS code). Multi-zone communes return an IRIS-weighted average of the
// commune's covered zones that have a cell for the requested rooms bucket.
func (idx *Index) Lookup(insee string, pieces int) (zoneRef, rentRow, bool) {
	return idx.LookupWithIRIS(insee, "", pieces)
}

// LookupWithIRIS resolves a commune (and optional 9-digit IRIS) + rooms bucket
// to its observed-rent cell. When iris is set and matches an IRIS entry in a
// multi-zone commune, the exact IRIS zone is used; otherwise a multi-zone
// commune blends ONLY the zones it covers, weighted by its IRIS row count in
// each zone (renormalized over the zones that have a cell for pieces).
func (idx *Index) LookupWithIRIS(insee, iris string, pieces int) (zoneRef, rentRow, bool) {
	if idx == nil {
		return zoneRef{}, rentRow{}, false
	}
	if iris != "" {
		if ref, ok := idx.irisZone[iris]; ok {
			cell, ok := idx.rents[rentKey(ref.agglo, ref.zone, pieces)]
			if !ok {
				return ref, rentRow{}, false
			}
			return ref, cell, true
		}
	}
	ref, ok := idx.inseeZone[insee]
	if !ok {
		return zoneRef{}, rentRow{}, false
	}
	if len(ref.multiZones) > 0 {
		cell, weights, ok := idx.blendMultiZone(ref, pieces)
		if !ok {
			return ref, rentRow{}, false
		}
		ref.usedWeights = weights
		return ref, cell, true
	}
	cell, ok := idx.rents[rentKey(ref.agglo, ref.zone, pieces)]
	if !ok {
		return ref, rentRow{}, false
	}
	return ref, cell, true
}

// blendMultiZone combines only the zones covering a multi-zone commune that
// carry a cell for pieces, weighted by the commune's IRIS count in each zone
// (renormalized to sum to 1).
func (idx *Index) blendMultiZone(ref zoneRef, pieces int) (rentRow, map[string]float64, bool) {
	type contrib struct {
		zone string
		w    int
		cell rentRow
	}
	var cs []contrib
	totalW := 0
	for _, mz := range ref.multiZones {
		w := ref.zoneWeights[mz]
		if w <= 0 {
			continue
		}
		cell, ok := idx.rents[rentKey(ref.agglo, mz, pieces)]
		if !ok || cell.MedianEURPerM2 <= 0 {
			continue
		}
		cs = append(cs, contrib{zone: mz, w: w, cell: cell})
		totalW += w
	}
	if len(cs) == 0 || totalW == 0 {
		return rentRow{}, nil, false
	}

	weighted := func(get func(rentRow) float64) float64 {
		var sum, wSum float64
		for _, c := range cs {
			v := get(c.cell)
			if v > 0 {
				fw := float64(c.w)
				sum += fw * v
				wSum += fw
			}
		}
		if wSum == 0 {
			return 0
		}
		return sum / wSum
	}

	var totalN int
	openEnded := false
	normW := make(map[string]float64, len(cs))
	for _, c := range cs {
		totalN += c.cell.N
		if c.cell.OpenEnded {
			openEnded = true
		}
		normW[c.zone] = float64(c.w) / float64(totalW)
	}

	return rentRow{
		Pieces:              pieces,
		OpenEnded:           openEnded,
		MedianEURPerM2:      round1(weighted(func(r rentRow) float64 { return r.MedianEURPerM2 })),
		ReletMedianEURPerM2: round1(weighted(func(r rentRow) float64 { return r.ReletMedianEURPerM2 })),
		Q1EURPerM2:          round1(weighted(func(r rentRow) float64 { return r.Q1EURPerM2 })),
		Q3EURPerM2:          round1(weighted(func(r rentRow) float64 { return r.Q3EURPerM2 })),
		SurfaceM2:           math.Round(weighted(func(r rentRow) float64 { return r.SurfaceM2 })),
		N:                   totalN,
	}, normW, true
}

// CommuneCount reports how many communes the index covers (across all agglos).
// Exposed for tests and operator diagnostics.
func (idx *Index) CommuneCount() int {
	if idx == nil {
		return 0
	}
	return len(idx.inseeZone)
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton lookup index, resolving the artifact from dir (the
// datadir) with a fallback to the embedded snapshot, parsed on first call. The
// dir from the first call wins for the process lifetime. A missing
// (non-embedded) artifact yields an empty index rather than an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.Load(set, dir, parseIndex)
}

// parseIndex decodes the plain-JSON artifact (oll.json is not gzipped) and
// builds the in-memory lookup maps.
func parseIndex(r io.Reader) (*Index, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	idx := &Index{
		inseeZone: map[string]zoneRef{},
		irisZone:  map[string]zoneRef{},
		rents:     map[string]rentRow{},
	}
	if len(raw) == 0 {
		return idx, nil
	}
	var p processed
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	for _, a := range p.Agglos {
		irisCounts := make(map[string]map[string]int)
		for _, iz := range a.IRISZones {
			idx.irisZone[iz.IRIS] = zoneRef{
				agglo:    a.Code,
				name:     a.Name,
				zone:     iz.Zone,
				label:    iz.Label,
				year:     a.Year,
				fromIRIS: true,
			}
			if len(iz.IRIS) >= 5 {
				com := iz.IRIS[:5]
				if irisCounts[com] == nil {
					irisCounts[com] = map[string]int{}
				}
				irisCounts[com][iz.Zone]++
			}
		}
		for _, z := range a.Zones {
			var weights map[string]int
			if len(z.MultiZones) > 0 {
				weights = make(map[string]int, len(z.MultiZones))
				counts := irisCounts[z.INSEE]
				for _, mz := range z.MultiZones {
					w := counts[mz]
					if w <= 0 {
						if len(counts) == 0 {
							w = 1
						} else {
							continue
						}
					}
					weights[mz] = w
				}
			}
			idx.inseeZone[z.INSEE] = zoneRef{
				agglo:       a.Code,
				name:        a.Name,
				zone:        z.Zone,
				label:       z.Label,
				year:        a.Year,
				multiZones:  z.MultiZones,
				zoneWeights: weights,
			}
		}
		for _, r := range a.Rents {
			if r.Zone == "" {
				continue // agglo-wide cells are ratio donors only, never queryable
			}
			idx.rents[rentKey(a.Code, r.Zone, r.Pieces)] = r
		}
	}
	return idx, nil
}
