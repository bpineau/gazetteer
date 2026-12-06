package zonageabc

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"

	"github.com/bpineau/gazetteer/helpers/communes"
)

//go:embed data/zonage_abc_communes.fxt
var embedded string

const processedName = "zonage_abc_communes.fxt"

// set binds the embedded extract to the datadir/refresh pipeline. Refresh
// downloads the upstream CSV and rebuilds the indexed JSON via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawCSVName, URL: rawCSVURL}},
	Transform: transform,
	Validate:  validate,
}

// Meta carries the manifest metadata for the embedded dataset.
type Meta struct {
	Source           string `json:"source"`
	DownloadedAt     string `json:"downloaded_at"`
	EffectiveDate    string `json:"effective_date"`
	RowCountCommunes int    `json:"row_count_communes"`
	Note             string `json:"note"`
}

// file is the shape of the artifact before it is encoded as a table, and the
// JSON shape of an Index.
type file struct {
	Meta     Meta            `json:"meta"`
	Communes map[string]Zone `json:"communes"`
}

// Index is the lookup index. It reads the embedded table in place
// (helpers/fixtab): loading it costs no heap.
type Index struct {
	Meta Meta

	rows *fixtab.Rows[zoneRow]
}

// zoneRow is a table row: fixtab stores structs.
type zoneRow struct{ Zone Zone }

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

// Lookup returns the zonage classification for the given INSEE. `ok`
// is false when the commune is absent (rare; only fires for INSEE
// codes that do not exist in the embedded revision). A Paris, Lyon or
// Marseille arrondissement code reads its parent commune's row (the
// dataset only carries 75056, 69123 and 13055), so a batch caller gets
// the same answer as the per-address Source.
func (idx *Index) Lookup(insee string) (Zone, bool) {
	if idx == nil {
		return ZoneUnknown, false
	}
	insee = communes.FoldArrondissement(strings.TrimSpace(insee))
	if insee == "" {
		return ZoneUnknown, false
	}
	r, ok := idx.rows.Lookup(insee)
	if !ok {
		return ZoneUnknown, false
	}
	return r.Zone, true
}

// Count returns the number of communes in the dataset.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rows.Len()
}

// NewIndex builds an Index from entries, for instance to inject a stub
// through Options.Index. The entries are copied. It panics when a code is not
// 5 bytes long.
func NewIndex(meta Meta, communes map[string]Zone) *Index {
	rows, err := fixtab.NewIndex(5, meta, toRows(communes))
	if err != nil {
		panic(err)
	}
	return &Index{Meta: meta, rows: rows}
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	idx := &Index{}
	rows, err := fixtab.OpenIndex[zoneRow](data, &idx.Meta)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	idx.rows = rows
	return idx, nil
}

// encodeTable writes f as the processed artifact.
func encodeTable(w io.Writer, f file) error {
	return fixtab.EncodeIndex(w, 5, f.Meta, toRows(f.Communes))
}

func toRows(zones map[string]Zone) map[string]zoneRow {
	rows := make(map[string]zoneRow, len(zones))
	for insee, z := range zones {
		rows[insee] = zoneRow{z}
	}
	return rows
}

// MarshalJSON encodes the Index as JSON: its metadata and one entry per code.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]Zone, idx.Count())}
	for insee, r := range idx.rows.All() {
		f.Communes[insee] = r.Zone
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
