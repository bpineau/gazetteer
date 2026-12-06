package filosofi

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/filosofi_communes.fxt
var embedded string

const processedName = "filosofi_communes.fxt"

// set binds the embedded Filosofi extract to the datadir/refresh pipeline.
// Refresh downloads the upstream CSV and rebuilds the indexed JSON.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawCSVName, URL: rawCSVURL}},
	Transform: transform,
	Validate:  validate,
}

// Entry carries the per-commune INSEE-Filosofi 2021 indicators.
// MedianEUR is the annual revenu disponible médian par UC (€).
// MinimaPct is the part des minima sociaux dans le revenu disponible
// (%) - used as a proxy for the (unavailable in the open commune CSV)
// taux de pauvreté TP60.
type Entry struct {
	MedianEUR int     `json:"median_eur"`
	MinimaPct float64 `json:"minima_pct,omitempty"`
}

// Meta carries the manifest metadata for the Filosofi dataset.
type Meta struct {
	Source            string `json:"source"`
	DownloadedAt      string `json:"downloaded_at"`
	DataYear          int    `json:"data_year"`
	RowCountCommunes  int    `json:"row_count_communes"`
	NationalMedianEUR int    `json:"national_median_eur"`
	Note              string `json:"note"`
}

// file is the shape of the artifact before it is encoded as a table, and the
// JSON shape of an Index.
type file struct {
	Meta     Meta             `json:"meta"`
	Communes map[string]Entry `json:"communes"`
}

// Index is the lookup index. It reads the embedded table in place
// (helpers/fixtab): loading it costs no heap.
type Index struct {
	Meta Meta

	rows *fixtab.Rows[Entry]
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

// parseIndex opens an artifact read from r, for Validate and tests. Load
// reads the embedded copy in place.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// Lookup returns the Filosofi entry for the given INSEE. `ok` is false
// when the commune is absent (secret statistique : ~3500 communes
// under the 50-household threshold are dropped by INSEE).
func (idx *Index) Lookup(insee string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return Entry{}, false
	}
	return idx.rows.Lookup(insee)
}

// Count returns the number of communes with at least the median
// indicator populated.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rows.Len()
}

// NewIndex builds an Index from entries, for instance to inject a stub
// through Options.Index. The entries are copied. It panics when a code is not
// 5 bytes long.
func NewIndex(meta Meta, communes map[string]Entry) *Index {
	rows, err := fixtab.NewIndex(5, meta, communes)
	if err != nil {
		panic(err)
	}
	return &Index{Meta: meta, rows: rows}
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	idx := &Index{}
	rows, err := fixtab.OpenIndex[Entry](data, &idx.Meta)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	idx.rows = rows
	return idx, nil
}

// encodeTable writes f as the processed artifact.
func encodeTable(w io.Writer, f file) error {
	return fixtab.EncodeIndex(w, 5, f.Meta, f.Communes)
}

// MarshalJSON encodes the Index as JSON: its metadata and one entry per code.
func (idx Index) MarshalJSON() ([]byte, error) {
	return json.Marshal(file{Meta: idx.Meta, Communes: maps.Collect(idx.rows.All())})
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
