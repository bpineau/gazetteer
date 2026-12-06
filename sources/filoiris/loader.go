package filoiris

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/internal/iriscrosswalk"
)

//go:embed data/filoiris.fxt
var embedded string

const processedName = "filoiris.fxt"

// set binds the embedded IRIS-Filosofi extract to the datadir/refresh
// pipeline. Refresh downloads the upstream INSEE zip and rebuilds the
// indexed (gzipped) JSON.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawZipName, URL: rawZipURL}},
	Transform: transform,
	Validate:  validate,
}

// Entry carries the per-IRIS INSEE-Filosofi 2021 disposable-income
// indicators.
type Entry struct {
	MedianEUR      int     `json:"median_eur"`
	PovertyRatePct float64 `json:"poverty_rate_pct,omitempty"`
	Gini           float64 `json:"gini,omitempty"`
}

// Meta carries the manifest metadata for the IRIS-Filosofi dataset.
type Meta struct {
	Source            string `json:"source"`
	DownloadedAt      string `json:"downloaded_at"`
	DataYear          int    `json:"data_year"`
	RowCountIRIS      int    `json:"row_count_iris"`
	NationalMedianEUR int    `json:"national_median_eur"`
	Note              string `json:"note"`
}

// file is the shape of the artifact before it is encoded as a table, and the
// JSON shape of an Index.
type file struct {
	Meta Meta             `json:"meta"`
	IRIS map[string]Entry `json:"iris"`
}

// Index is the lookup index. It reads the embedded table in place
// (helpers/fixtab): loading it costs no heap.
type Index struct {
	Meta Meta

	rows *fixtab.Rows[Entry]
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded copy, parsed on first
// call. Subsequent calls are constant-time and ignore dir — the dir from
// the first call wins for the process lifetime. A dataset that is neither
// in the datadir nor embedded yields an empty index (graceful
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

// Lookup returns the Filosofi entry for the given IRIS code, falling back to
// a verified 1-to-1 pre-merger IRIS code when the current code is absent from
// an older INSEE vintage (e.g. Pierrefitte-sur-Seine merged into Saint-Denis).
// ok is false when the IRIS is absent (outside the >=5000-inhabitant perimeter,
// or suppressed for statistical secrecy).
func (idx *Index) Lookup(iris string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	iris = strings.TrimSpace(iris)
	if iris == "" {
		return Entry{}, false
	}
	if e, ok := idx.rows.Lookup(iris); ok {
		return e, true
	}
	if old, ok := iriscrosswalk.Legacy(iris); ok {
		return idx.rows.Lookup(old)
	}
	return Entry{}, false
}

// Count returns the number of IRIS with at least the median indicator
// populated.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rows.Len()
}

// NewIndex builds an Index from entries, for instance to inject a stub
// through Options.Index. The entries are copied. It panics when a code is not
// 9 bytes long.
func NewIndex(meta Meta, iris map[string]Entry) *Index {
	rows, err := fixtab.NewIndex(9, meta, iris)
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
	return fixtab.EncodeIndex(w, 9, f.Meta, f.IRIS)
}

// MarshalJSON encodes the Index as JSON: its metadata and one entry per code.
func (idx Index) MarshalJSON() ([]byte, error) {
	return json.Marshal(file{Meta: idx.Meta, IRIS: maps.Collect(idx.rows.All())})
}

// UnmarshalJSON decodes the JSON that MarshalJSON writes.
func (idx *Index) UnmarshalJSON(b []byte) error {
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *NewIndex(f.Meta, f.IRIS)
	return nil
}
