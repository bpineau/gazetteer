package chomage

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/chomage_zones_emploi.fxt
var embedded string

const processedName = "chomage_zones_emploi.fxt"

// set binds the embedded chômage extract to the datadir/refresh pipeline.
// Refresh downloads the two INSEE inputs (the per-ZE quarterly rates xlsx
// and the commune appartenance ZIP) and rebuilds the processed artifact via
// transform; Open resolves datadir > embed.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw: []dataset.File{
		{Name: ratesRawName, URL: ratesURL},
		{Name: appartRawName, URL: appartURL},
	},
	Transform: transform,
	Validate:  validate,
}

// ZoneEntry carries one zone d'emploi's metadata + recent quarterly
// unemployment-rate series (oldest first). The series aligns 1:1 with
// Index.Quarters.
type ZoneEntry struct {
	Label   string    `json:"label,omitempty"`
	RatePct []float64 `json:"rate_pct"`
}

// Meta carries the manifest metadata for the embedded dataset.
type Meta struct {
	Source          string  `json:"source"`
	SeriesStart     string  `json:"series_start"`
	SeriesEnd       string  `json:"series_end"`
	QuarterCount    int     `json:"quarter_count"`
	ZECount         int     `json:"ze_count"`
	CommuneCount    int     `json:"commune_count"`
	NationalRatePct float64 `json:"national_rate_pct"`
	Note            string  `json:"note,omitempty"`
}

// file is the JSON shape of an Index. The artifact is a table of the
// communes (helpers/fixtab) whose metadata is this shape without them.
type file struct {
	Meta                  Meta                 `json:"meta"`
	Quarters              []string             `json:"quarters"`
	NationalRatePctSeries []float64            `json:"national_rate_pct_series"`
	Zones                 map[string]ZoneEntry `json:"zes"`
	Communes              map[string]string    `json:"communes,omitempty"`
}

// Index is the per-commune-and-zone lookup index. INSEE → ZE2020 code,
// read in place from the embedded table, then ZE2020 code → labelled rate
// series.
type Index struct {
	Meta                  Meta
	Quarters              []string
	NationalRatePctSeries []float64
	Zones                 map[string]ZoneEntry

	communes *fixtab.Rows[zoneOf]
}

// zoneOf is a table row: the zone d'emploi of a commune.
type zoneOf struct{ ZE string }

func newIndex(f file) *Index {
	rows := make(map[string]zoneOf, len(f.Communes))
	for insee, ze := range f.Communes {
		rows[insee] = zoneOf{ze}
	}
	f.Communes = nil
	t, err := fixtab.NewIndex(5, f, rows)
	if err != nil {
		panic(err)
	}
	return &Index{Meta: f.Meta, Quarters: f.Quarters, NationalRatePctSeries: f.NationalRatePctSeries, Zones: f.Zones, communes: t}
}

// encodeTable writes f as the processed artifact.
func encodeTable(w io.Writer, f file) error {
	rows := make(map[string]zoneOf, len(f.Communes))
	for insee, ze := range f.Communes {
		rows[insee] = zoneOf{ze}
	}
	f.Communes = nil
	return fixtab.EncodeIndex(w, 5, f, rows)
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	var f file
	t, err := fixtab.OpenIndex[zoneOf](data, &f)
	if err != nil {
		return nil, fmt.Errorf("chomage: %w", err)
	}
	return &Index{Meta: f.Meta, Quarters: f.Quarters, NationalRatePctSeries: f.NationalRatePctSeries, Zones: f.Zones, communes: t}, nil
}

// MarshalJSON encodes the Index in its JSON shape.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Quarters: idx.Quarters, NationalRatePctSeries: idx.NationalRatePctSeries, Zones: idx.Zones, Communes: map[string]string{}}
	for insee, r := range idx.communes.All() {
		f.Communes[insee] = r.ZE
	}
	return json.Marshal(f)
}

// UnmarshalJSON decodes the JSON shape of an Index.
func (idx *Index) UnmarshalJSON(b []byte) error {
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *newIndex(f)
	return nil
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded copy, and parsing it on
// first call. Subsequent calls are constant-time and ignore dir — the dir
// from the first call wins for the process lifetime. A dataset that is
// neither in the datadir nor embedded yields an empty index (graceful
// degradation), not an error.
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

// LookupZE returns the zone d'emploi 2020 code for the given INSEE.
// `ok` is false when the commune is absent from the crosswalk.
func (idx *Index) LookupZE(insee string) (string, bool) {
	if idx == nil {
		return "", false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return "", false
	}
	r, ok := idx.communes.Lookup(insee)
	return r.ZE, ok
}

// LookupZone returns the rate-series entry for the given ZE2020 code.
// `ok` is false when the zone is absent (unexpected — every ZE in the
// crosswalk has a row in the series file).
func (idx *Index) LookupZone(zeCode string) (ZoneEntry, bool) {
	if idx == nil {
		return ZoneEntry{}, false
	}
	zeCode = strings.TrimSpace(zeCode)
	if zeCode == "" {
		return ZoneEntry{}, false
	}
	e, ok := idx.Zones[zeCode]
	return e, ok
}

// CommuneCount returns the number of communes in the embedded crosswalk.
func (idx *Index) CommuneCount() int {
	if idx == nil {
		return 0
	}
	return idx.communes.Len()
}

// ZoneCount returns the number of distinct zones d'emploi in the index.
func (idx *Index) ZoneCount() int {
	if idx == nil {
		return 0
	}
	return len(idx.Zones)
}
