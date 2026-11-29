package cartofriches

import (
	"embed"
	"encoding/json"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/columnar"
)

//go:embed data/cartofriches_communes.json.gz
var embedFS embed.FS

// set binds the embedded Cartofriches extract to the datadir/refresh
// pipeline. Refresh downloads the Cerema friches-standard CSV (one row per
// referenced site) and rebuilds the per-commune aggregate via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     embedFS,
	Processed: dataset.File{Name: "cartofriches_communes.json.gz"},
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

// Index is the per-INSEE lookup index. The type and status breakdowns sit in
// tables rather than two maps per commune, which would weigh several times
// more.
type Index struct {
	Meta Meta

	byType, byStatus *columnar.Table[string, int]
	// rows is indexed by the row number of byType. byStatus holds the same
	// communes, so its row numbers are the same.
	rows []row
}

type row struct {
	label            string
	sites, surfaceM2 int
}

// NewIndex builds an Index from per-commune entries, for instance to inject a
// stub through Options.Index. The entries are copied.
func NewIndex(meta Meta, communes map[string]Entry) *Index {
	types := make(map[string]map[string]int, len(communes))
	statuses := make(map[string]map[string]int, len(communes))
	for insee, e := range communes {
		types[insee], statuses[insee] = e.ByType, e.ByStatus
	}
	idx := &Index{
		Meta:     meta,
		byType:   columnar.New(types),
		byStatus: columnar.New(statuses),
		rows:     make([]row, len(communes)),
	}
	for insee, e := range communes {
		r, _ := idx.byType.Row(insee)
		idx.rows[r] = row{label: e.Label, sites: e.SiteCount, surfaceM2: e.TotalSurfaceM2}
	}
	return idx
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded copy, and parsing it on
// first call. Subsequent calls are constant-time and ignore dir — the dir
// from the first call wins for the process lifetime. A dataset that is
// neither in the datadir nor embedded yields an empty index (graceful
// degradation), not an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.Load(set, dir, parseIndex)
}

// parseIndex decodes the gzipped-JSON extract into an Index.
func parseIndex(r io.Reader) (*Index, error) {
	f, err := dataset.ReadGzJSON[file](r, Name)
	if err != nil {
		return nil, err
	}
	return NewIndex(f.Meta, f.Communes), nil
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
	r, ok := idx.byType.Row(insee)
	if !ok {
		return Entry{}, false
	}
	x := idx.rows[r]
	return Entry{
		Label:          x.label,
		SiteCount:      x.sites,
		ByType:         nilIfEmpty(idx.byType.At(r)),
		ByStatus:       nilIfEmpty(idx.byStatus.At(r)),
		TotalSurfaceM2: x.surfaceM2,
	}, true
}

func nilIfEmpty(m map[string]int) map[string]int {
	if len(m) == 0 {
		return nil
	}
	return m
}

// Count returns the number of communes hosting at least one site.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.byType.Len()
}

// MarshalJSON encodes the Index in the shape of the processed artifact.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]Entry, idx.Count())}
	for insee := range idx.byType.All() {
		f.Communes[insee], _ = idx.Lookup(insee)
	}
	return json.Marshal(f)
}

// UnmarshalJSON decodes the shape of the processed artifact.
func (idx *Index) UnmarshalJSON(b []byte) error {
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *NewIndex(f.Meta, f.Communes)
	return nil
}
