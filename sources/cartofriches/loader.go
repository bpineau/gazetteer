package cartofriches

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/cartofriches_communes.fxt
var embedded string

const processedName = "cartofriches_communes.fxt"

// set binds the embedded Cartofriches extract to the datadir/refresh
// pipeline. Refresh downloads the Cerema friches-standard CSV (one row per
// referenced site) and rebuilds the per-commune aggregate via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

// Entry is one commune's aggregate row.
type Entry struct {
	Label          string         `json:"label,omitempty"`
	SiteCount      int            `json:"n"`
	ByType         map[string]int `json:"by_type,omitempty"`
	ByStatus       map[string]int `json:"by_status,omitempty"`
	TotalSurfaceM2 int            `json:"total_surface_m2,omitempty"`
}

// Meta carries the manifest metadata for the embedded extract.
type Meta struct {
	Source           string `json:"source"`
	RowCountCommunes int    `json:"row_count_communes"`
	RowCountSites    int    `json:"row_count_sites"`
	Note             string `json:"note"`
}

// file is the processed artifact: one entry per commune.
type file struct {
	Meta     Meta             `json:"meta"`
	Communes map[string]Entry `json:"communes"`
}

// Index is the per-INSEE lookup index. It reads the embedded table in place
// (helpers/fixtab): the label, the counts, then one column per site type and
// per status.
type Index struct {
	Meta Meta

	t                       *fixtab.Table
	label, sites, surfaceM2 int
	types, statuses         []namedColumn
}

type namedColumn struct {
	name string
	col  int
}

const (
	typePrefix   = "type:"
	statusPrefix = "status:"
)

// NewIndex builds an Index from per-commune entries, for instance to inject a
// stub through Options.Index. The entries are copied. It panics when a code is
// not 5 bytes long.
func NewIndex(meta Meta, communes map[string]Entry) *Index {
	var buf bytes.Buffer
	if err := encodeTable(&buf, file{Meta: meta, Communes: communes}); err != nil {
		panic(err)
	}
	idx, err := parseTable(buf.String())
	if err != nil {
		panic(err)
	}
	return idx
}

// encodeTable writes f as the processed artifact.
func encodeTable(w io.Writer, f file) error {
	types, statuses := map[string]bool{}, map[string]bool{}
	for _, e := range f.Communes {
		for k := range e.ByType {
			types[k] = true
		}
		for k := range e.ByStatus {
			statuses[k] = true
		}
	}
	typeNames, statusNames := slices.Sorted(maps.Keys(types)), slices.Sorted(maps.Keys(statuses))
	cols := make([]fixtab.Column, 0, 3+len(typeNames)+len(statusNames))
	cols = append(cols,
		fixtab.Column{Name: "label", Kind: fixtab.String},
		fixtab.Column{Name: "sites", Kind: fixtab.Int},
		fixtab.Column{Name: "surface_m2", Kind: fixtab.Int})
	for _, n := range typeNames {
		cols = append(cols, fixtab.Column{Name: typePrefix + n, Kind: fixtab.Int})
	}
	for _, n := range statusNames {
		cols = append(cols, fixtab.Column{Name: statusPrefix + n, Kind: fixtab.Int})
	}
	rows := make(map[string][]fixtab.Value, len(f.Communes))
	for insee, e := range f.Communes {
		row := make([]fixtab.Value, 0, len(cols))
		row = append(row, fixtab.S(e.Label), fixtab.I(int64(e.SiteCount)), fixtab.I(int64(e.TotalSurfaceM2)))
		for _, n := range typeNames {
			row = append(row, optInt(e.ByType, n))
		}
		for _, n := range statusNames {
			row = append(row, optInt(e.ByStatus, n))
		}
		rows[insee] = row
	}
	meta, err := json.Marshal(f.Meta)
	if err != nil {
		return err
	}
	return fixtab.Encode(w, 5, string(meta), cols, rows)
}

func optInt(m map[string]int, k string) fixtab.Value {
	if n, ok := m[k]; ok {
		return fixtab.I(int64(n))
	}
	return fixtab.Value{}
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	t, err := fixtab.Open(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	idx := &Index{t: t}
	if err := json.Unmarshal([]byte(t.Meta()), &idx.Meta); err != nil {
		return nil, fmt.Errorf("%s: metadata: %w", Name, err)
	}
	for _, c := range []struct {
		name string
		dst  *int
	}{{"label", &idx.label}, {"sites", &idx.sites}, {"surface_m2", &idx.surfaceM2}} {
		col, ok := t.Column(c.name)
		if !ok {
			return nil, fmt.Errorf("%s: missing column %q", Name, c.name)
		}
		*c.dst = col
	}
	for c := range t.Columns() {
		name := t.ColumnName(c)
		if n, ok := strings.CutPrefix(name, typePrefix); ok {
			idx.types = append(idx.types, namedColumn{n, c})
		} else if n, ok := strings.CutPrefix(name, statusPrefix); ok {
			idx.statuses = append(idx.statuses, namedColumn{n, c})
		}
	}
	return idx, nil
}

// breakdown returns the present columns of row r as a map, nil when none is,
// as in the artifact.
func (idx *Index) breakdown(r int, cols []namedColumn) map[string]int {
	var m map[string]int
	for _, c := range cols {
		if n, ok := idx.t.Int(r, c.col); ok {
			if m == nil {
				m = make(map[string]int)
			}
			m[c.name] = int(n)
		}
	}
	return m
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded copy, and parsing it on
// first call. Subsequent calls are constant-time and ignore dir - the dir
// from the first call wins for the process lifetime. A dataset that is
// neither in the datadir nor embedded yields an empty index (graceful
// degradation), not an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// parseIndex decodes the gzipped-JSON extract into an Index.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// Lookup returns the aggregate entry for the given INSEE, with breakdown
// maps the caller owns (nil when empty, as in the artifact). `ok` is
// false when the commune hosts no Cartofriches-referenced site.
func (idx *Index) Lookup(insee string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return Entry{}, false
	}
	r, ok := idx.t.Row(insee)
	if !ok {
		return Entry{}, false
	}
	e := Entry{ByType: idx.breakdown(r, idx.types), ByStatus: idx.breakdown(r, idx.statuses)}
	e.Label, _ = idx.t.String(r, idx.label)
	sites, _ := idx.t.Int(r, idx.sites)
	surface, _ := idx.t.Int(r, idx.surfaceM2)
	e.SiteCount, e.TotalSurfaceM2 = int(sites), int(surface)
	return e, true
}

// Count returns the number of communes hosting at least one site.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.t.Len()
}

// MarshalJSON encodes the Index as JSON: its metadata and one entry per code.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]Entry, idx.Count())}
	for r := range idx.Count() {
		insee := idx.t.Key(r)
		f.Communes[insee], _ = idx.Lookup(insee)
	}
	return json.Marshal(f)
}

// UnmarshalJSON decodes the JSON that MarshalJSON writes.
func (idx *Index) UnmarshalJSON(b []byte) error {
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *NewIndex(f.Meta, f.Communes)
	return nil
}
