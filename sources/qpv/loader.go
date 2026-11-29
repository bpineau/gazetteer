package qpv

import (
	"cmp"
	_ "embed"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/communes"
	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/geoindex"
	"github.com/bpineau/gazetteer/helpers/geopoly"
)

//go:embed data/qpv.fxt
var embedded string

const processedName = "qpv.fxt"

// set binds the embedded contours to the datadir/refresh pipeline. Refresh
// downloads the upstream ANCT QPV 2024 contours ZIP and the PLM
// arrondissement contours, and rebuilds the table via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}, {Name: rawArrName, URL: rawArrURL}},
	Transform: transform,
	Validate:  validate,
}

// qpvRow is one QPV in the compact embedded artifact: its identity, hosting
// commune INSEE codes, and boundary geometry ([polygon][ring][vertex][lon,lat]).
type qpvRow struct {
	Code     string           `json:"code"`
	Label    string           `json:"label,omitempty"`
	INSEE    []string         `json:"insee,omitempty"`
	Polygons geoindex.Compact `json:"g"`
}

// Meta carries the manifest metadata for the embedded artifact.
type Meta struct {
	Source      string `json:"source"`
	RowCountQPV int    `json:"row_count_qpv"`
	RowCountCom int    `json:"row_count_communes"`
	CRS         string `json:"crs"`
	Note        string `json:"note"`
}

// processed is what the transform builds, before encodeTable writes it.
type processed struct {
	Meta Meta     `json:"meta"`
	QPVs []qpvRow `json:"qpvs"`
}

// Entry is one commune's QPV list (used by the commune-level fallback).
type Entry struct {
	Label string
	QPVs  []QPV
}

// Index is the in-memory QPV contour index: a geoindex of QPV polygons for
// point-in-polygon (payload is the QPV identity), and a commune→QPVs map for
// the coordinate-less fallback.
type Index struct {
	Meta      Meta
	geo       *geoindex.Index[QPV]
	byCommune map[string]Entry

	// plmResolved records the Paris / Lyon / Marseille parents whose
	// artifact carries per-arrondissement membership (the transform
	// resolves it from the arrondissement contours). For those, an
	// arrondissement answers for itself; for an artifact that names only
	// the parent, an arrondissement falls back on the parent's list.
	plmResolved map[string]bool
}

// resolvePoint returns the QPV whose polygon contains (lat, lon), or nil when
// the point is outside every QPV. The bbox pre-filter keeps the O(n) scan
// cheap. Features are kept in code-sorted order (see parse / NewIndexForTest),
// so the first cover wins deterministically on a shared boundary.
func (idx *Index) resolvePoint(lat, lon float64) *QPV {
	if idx == nil {
		return nil
	}
	if h, ok := idx.geo.Resolve(lat, lon); ok {
		return &h
	}
	return nil
}

// nearest returns the QPV whose BOUNDARY is closest to (lat, lon) and that
// distance in metres, considering only QPVs whose boundary falls
// within maxMeters. Returns nil when none qualifies.
func (idx *Index) nearest(lat, lon, maxMeters float64) (*QPV, float64) {
	if idx == nil {
		return nil, 0
	}
	if h, dist, ok := idx.geo.Nearest(lat, lon, maxMeters); ok {
		return &h, dist
	}
	return nil, 0
}

// lookupCommune returns the commune's QPV entry; ok is false when the commune
// hosts no QPV.
func (idx *Index) lookupCommune(insee string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	insee = idx.communeKey(insee)
	if insee == "" {
		return Entry{}, false
	}
	e, ok := idx.byCommune[insee]
	return e, ok
}

// communeKey is the key a commune INSEE is looked up under: the code itself,
// except a Paris / Lyon / Marseille arrondissement whose artifact carries no
// per-arrondissement membership, which falls back on its parent commune.
func (idx *Index) communeKey(insee string) string {
	insee = strings.TrimSpace(insee)
	if parent := communes.FoldArrondissement(insee); parent != insee && !idx.plmResolved[parent] {
		return parent
	}
	return insee
}

// HasQPV reports whether the commune identified by its INSEE code hosts at
// least one QPV. This is a coordinate-free commune-level test; it does not
// check whether a specific point falls inside a QPV polygon.
//
// A Paris / Lyon / Marseille arrondissement answers for itself: Paris 18e
// hosts QPVs, Paris 7e none, though the contours name both "Paris". The
// parent code (75056, 69123, 13055) answers for the whole city.
func (idx *Index) HasQPV(insee string) bool {
	_, ok := idx.lookupCommune(insee)
	return ok
}

// PolygonCount reports the number of QPV polygons in the index.
func (idx *Index) PolygonCount() int {
	if idx == nil {
		return 0
	}
	return idx.geo.Len()
}

// CommuneCount reports the number of communes hosting at least one QPV.
func (idx *Index) CommuneCount() int {
	if idx == nil {
		return 0
	}
	return len(idx.byCommune)
}

// FeatureForTest is one in-memory QPV used by NewIndexForTest to build an Index
// without a dataset artifact.
type FeatureForTest struct {
	Code     string
	Label    string
	INSEE    []string
	Polygons geopoly.MultiPolygon
}

// NewIndexForTest builds an Index from in-memory QPV polygons. Test seam:
// production callers use Load. Commune membership folds arrondissements, same
// as the real build.
func NewIndexForTest(feats []FeatureForTest) *Index {
	idx := &Index{byCommune: map[string]Entry{}, plmResolved: map[string]bool{}}
	gfeats := make([]geoindex.Feature[QPV], 0, len(feats))
	for _, f := range feats {
		gfeats = append(gfeats, geoindex.NewFeature(QPV{Code: f.Code, Label: f.Label}, f.Polygons))
		idx.addCommunes(f.INSEE, f.Code, f.Label)
	}
	idx.geo = geoindex.New(gfeats)
	idx.Meta = Meta{RowCountQPV: idx.geo.Len(), RowCountCom: len(idx.byCommune)}
	return idx
}

// addCommunes inserts a QPV into the commune→QPVs index under every hosting
// INSEE. An arrondissement code is indexed under itself AND under its parent
// commune (once per QPV), and marks the parent as resolved per
// arrondissement; a parent code is indexed under the parent.
func (idx *Index) addCommunes(insees []string, code, label string) {
	q := QPV{Code: code, Label: label}
	added := map[string]bool{}
	add := func(key string) {
		if key == "" || added[key] {
			return
		}
		added[key] = true
		e := idx.byCommune[key]
		e.QPVs = append(e.QPVs, q)
		idx.byCommune[key] = e
	}
	for _, raw := range insees {
		ins := strings.TrimSpace(raw)
		if parent := communes.FoldArrondissement(ins); parent != ins {
			idx.plmResolved[parent] = true
			add(ins)
			add(parent)
			continue
		}
		add(ins)
	}
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton contour index, resolving the artifact from dir
// (the datadir) with a fallback to the embedded snapshot, parsed on first call.
// The dir from the first call wins for the process lifetime. A missing
// (non-embedded) artifact yields an empty index rather than an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// parseIndex opens an artifact read from r, for Validate and tests.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// qpvCell is a row of the artifact table, keyed by QPV code: the label, the
// hosting INSEE codes joined by commas, the encoded geometry, its bounding
// box (geopoly.MultiPolygon.Bound), and the QPV's rank in the transform's
// list, which orders both the features and each commune's QPVs.
type qpvCell struct {
	Label, INSEE                   string
	G                              string `fixtab:"blob"`
	MinLon, MinLat, MaxLon, MaxLat float64
	Order                          int
}

// encodeTable writes p as the artifact table, its Meta as metadata. A
// repeated code is an error.
func encodeTable(w io.Writer, p processed) error {
	cells := make(map[string]qpvCell, len(p.QPVs))
	width := 1
	for i, r := range p.QPVs {
		if _, dup := cells[r.Code]; dup {
			return fmt.Errorf("%s: QPV %s listed twice", Name, r.Code)
		}
		mp := r.Polygons.MultiPolygon()
		b := mp.Bound()
		cells[r.Code] = qpvCell{
			Label: r.Label, INSEE: strings.Join(r.INSEE, ","), G: string(geoindex.Encode(mp)),
			MinLon: b.MinLon, MinLat: b.MinLat, MaxLon: b.MaxLon, MaxLat: b.MaxLat, Order: i,
		}
		width = max(width, len(r.Code))
	}
	return fixtab.EncodeIndex(w, width, p.Meta, cells)
}

// parseTable opens the artifact in place: the features read their geometry
// from it, and the commune index is rebuilt from its INSEE lists.
func parseTable(data string) (*Index, error) {
	idx := &Index{byCommune: map[string]Entry{}, plmResolved: map[string]bool{}}
	cells, err := fixtab.OpenIndex[qpvCell](data, &idx.Meta)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	type row struct {
		code string
		c    qpvCell
	}
	rows := make([]row, 0, cells.Len())
	for code, c := range cells.All() {
		if err := geoindex.Encoded(c.G).Check(); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, code, err)
		}
		rows = append(rows, row{code, c})
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.c.Order, b.c.Order) })
	gfeats := make([]geoindex.Feature[QPV], 0, len(rows))
	for _, r := range rows {
		bbox := geopoly.BBox{MinLon: r.c.MinLon, MinLat: r.c.MinLat, MaxLon: r.c.MaxLon, MaxLat: r.c.MaxLat}
		gfeats = append(gfeats, geoindex.NewEncodedFeature(QPV{Code: r.code, Label: r.c.Label}, geoindex.Encoded(r.c.G), bbox))
		var insees []string
		if r.c.INSEE != "" {
			insees = strings.Split(r.c.INSEE, ",")
		}
		idx.addCommunes(insees, r.code, r.c.Label)
	}
	idx.geo = geoindex.New(gfeats)
	return idx, nil
}
