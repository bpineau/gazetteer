package iris

import (
	_ "embed"
	"fmt"
	"io"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/geoindex"
	"github.com/bpineau/gazetteer/helpers/geopoly"
)

//go:embed data/iris.fxt
var embedded string

const processedName = "iris.fxt"

// set binds the embedded contours to their Opendatasoft upstream.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

// irisRow is one IRIS as the transform builds it: its identity and boundary
// geometry ([polygon][ring][vertex][lon,lat]).
type irisRow struct {
	Code     string           `json:"code"`
	Nom      string           `json:"nom"`
	Typ      string           `json:"typ"`
	Polygons geoindex.Compact `json:"g"`
}

// processed is what the transform encodes as the artifact table.
type processed struct {
	Iris []irisRow `json:"iris"`
}

// irisID is the per-feature payload carried by the geoindex: an IRIS identity.
type irisID struct {
	code, nom, typ string
}

// irisCell is a row of the artifact table, keyed by IRIS code: the identity,
// the encoded geometry and its bounding box (geopoly.MultiPolygon.Bound).
type irisCell struct {
	Nom, Typ                       string
	G                              string `fixtab:"blob"`
	MinLon, MinLat, MaxLon, MaxLat float64
}

// Index is the IRIS contour index: a geoindex of IRIS polygons for
// point-in-polygon, read in place from the embedded table (helpers/fixtab),
// plus lookups by code on that table.
type Index struct {
	geo   *geoindex.Index[irisID]
	cells *fixtab.Rows[irisCell]
}

// resolve returns the IRIS whose polygon contains (lat, lon). ok is false when
// the point is outside the covered perimeter.
//
// Features are stored in code-sorted order (the table's), so the first covering
// polygon wins deterministically when a point lands on a boundary shared by two
// IRIS: a negligible case given coordinates are real geocodes and boundaries
// are rounded to ~1 m. The bbox pre-filter keeps the O(n) scan cheap (one call
// per normalized address).
func (idx *Index) resolve(lat, lon float64) (code, nom, typ string, ok bool) {
	if idx == nil {
		return "", "", "", false
	}
	id, ok := idx.geo.Resolve(lat, lon)
	if !ok {
		return "", "", "", false
	}
	return id.code, id.nom, id.typ, true
}

// lookupCode returns the name/type for a known IRIS code (used when a Listing
// already carries a resolved IRIS, to avoid re-running point-in-polygon).
func (idx *Index) lookupCode(code string) (nom, typ string, ok bool) {
	if idx == nil {
		return "", "", false
	}
	c, ok := idx.cells.Lookup(code)
	return c.Nom, c.Typ, ok
}

// Count reports the number of IRIS in the perimeter.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.geo.Len()
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton contour index, resolving the artifact from dir (the
// datadir) with a fallback to the embedded snapshot, opened on first call. The
// dir from the first call wins for the process lifetime. A missing
// (non-embedded) artifact yields an empty index rather than an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// parseTable opens the artifact in place and builds the features on it.
func parseTable(data string) (*Index, error) {
	cells, err := fixtab.OpenRows[irisCell](data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	feats := make([]geoindex.Feature[irisID], 0, cells.Len())
	for code, c := range cells.All() {
		g := geoindex.Encoded(c.G)
		if err := g.Check(); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, code, err)
		}
		bbox := geopoly.BBox{MinLon: c.MinLon, MinLat: c.MinLat, MaxLon: c.MaxLon, MaxLat: c.MaxLat}
		feats = append(feats, geoindex.NewEncodedFeature(irisID{code: code, nom: c.Nom, typ: c.Typ}, g, bbox))
	}
	return &Index{geo: geoindex.New(feats), cells: cells}, nil
}

// parseIndex opens an artifact read from r, for Validate and tests.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// encodeTable writes p as the artifact table. A repeated code is an error.
func encodeTable(w io.Writer, p processed) error {
	cells := make(map[string]irisCell, len(p.Iris))
	for _, r := range p.Iris {
		if _, dup := cells[r.Code]; dup {
			return fmt.Errorf("%s: IRIS %s listed twice", Name, r.Code)
		}
		mp := r.Polygons.MultiPolygon()
		b := mp.Bound()
		cells[r.Code] = irisCell{
			Nom: r.Nom, Typ: r.Typ, G: string(geoindex.Encode(mp)),
			MinLon: b.MinLon, MinLat: b.MinLat, MaxLon: b.MaxLon, MaxLat: b.MaxLat,
		}
	}
	return fixtab.EncodeRows(w, 9, "", cells)
}
