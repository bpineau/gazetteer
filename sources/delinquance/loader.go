package delinquance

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

//go:embed data/delinquance_communes.fxt
var embedded string

// set binds the embedded extract to the datadir/refresh pipeline. Refresh
// downloads the upstream SSMSI commune CSV and rebuilds the table via
// transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

const processedName = "delinquance_communes.fxt"

// Entry is one commune's row from the SSMSI dataset.
type Entry struct {
	// Population is the INSEE-published resident population the SSMSI
	// uses as the rate denominator.
	Population int `json:"pop"`
	// Rates maps indicator handles to per-thousand rates (events per
	// 1 000 inhabitants, or per 1 000 logements for burglary).
	Rates map[string]float64 `json:"ind"`
}

// Meta carries the manifest metadata for the embedded extract.
type Meta struct {
	Source           string   `json:"source"`
	DataYear         int      `json:"data_year"`
	Unit             string   `json:"unit"`
	RowCountCommunes int      `json:"row_count_communes"`
	Indicators       []string `json:"indicators"`
	Note             string   `json:"note"`
}

// file is the shape of the artifact before it is encoded as a table, and the
// JSON shape of an Index.
type file struct {
	Meta     Meta             `json:"meta"`
	Communes map[string]Entry `json:"communes"`
}

// Index is the per-INSEE lookup index. It reads the embedded table in place
// (helpers/fixtab): loading it costs no heap beyond the column names.
type Index struct {
	Meta Meta

	t *fixtab.Table
	// pop and the columns of the three indicators classifyRates reads,
	// -1 when the table has no such column.
	pop, dt, vof, ru int
	// rates lists the indicator columns, in table order.
	rates []rateColumn
}

type rateColumn struct {
	name string
	col  int
}

// NewIndex builds an Index from per-commune entries, for instance to inject a
// stub through Options.Index. The entries are copied.
func NewIndex(meta Meta, communes map[string]Entry) *Index {
	var buf bytes.Buffer
	if err := encodeTable(&buf, file{Meta: meta, Communes: communes}); err != nil {
		panic(err) // the entries carry no key of a bad width that Load could ever see
	}
	idx, err := parseTable(buf.String())
	if err != nil {
		panic(err)
	}
	return idx
}

// encodeTable writes f as the processed artifact: a population column, then
// one Float column per indicator, named after it. The metadata is f.Meta as
// JSON.
func encodeTable(w io.Writer, f file) error {
	names := map[string]bool{}
	for _, n := range f.Meta.Indicators {
		names[n] = true
	}
	for _, e := range f.Communes {
		for n := range e.Rates {
			names[n] = true
		}
	}
	cols := make([]fixtab.Column, 1, 1+len(names))
	cols[0] = fixtab.Column{Name: popColumn, Kind: fixtab.Int}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		cols = append(cols, fixtab.Column{Name: rateColumnPrefix + n, Kind: fixtab.Float})
	}
	rows := make(map[string][]fixtab.Value, len(f.Communes))
	for insee, e := range f.Communes {
		row := make([]fixtab.Value, len(cols))
		row[0] = fixtab.I(int64(e.Population))
		for i, c := range cols[1:] {
			if v, ok := e.Rates[strings.TrimPrefix(c.Name, rateColumnPrefix)]; ok {
				row[i+1] = fixtab.F(v)
			}
		}
		rows[insee] = row
	}
	meta, err := json.Marshal(f.Meta)
	if err != nil {
		return err
	}
	return fixtab.Encode(w, 5, string(meta), cols, rows)
}

const (
	popColumn        = "pop"
	rateColumnPrefix = "rate:"
)

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	t, err := fixtab.Open(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	idx := &Index{t: t, pop: -1, dt: -1, vof: -1, ru: -1}
	if err := json.Unmarshal([]byte(t.Meta()), &idx.Meta); err != nil {
		return nil, fmt.Errorf("%s: metadata: %w", Name, err)
	}
	if c, ok := t.Column(popColumn); ok {
		idx.pop = c
	}
	for c := range t.Columns() {
		name, ok := strings.CutPrefix(t.ColumnName(c), rateColumnPrefix)
		if !ok {
			continue
		}
		idx.rates = append(idx.rates, rateColumn{name: name, col: c})
		switch name {
		case "drug_trafficking":
			idx.dt = c
		case "violence_outside_family":
			idx.vof = c
		case "robbery_unarmed":
			idx.ru = c
		}
	}
	return idx, nil
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded copy, and opening it on
// first call. Subsequent calls are constant-time and ignore dir: the dir
// from the first call wins for the process lifetime. A dataset that is
// neither in the datadir nor embedded yields an empty index (graceful
// degradation), not an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// Lookup returns the entry for the given INSEE, with a Rates map the caller
// owns. `ok` is false when the commune is absent (rare: typically the smallest
// communes, with every indicator masked by the secret-statistique rule).
func (idx *Index) Lookup(insee string) (Entry, bool) {
	r, ok := idx.row(insee)
	if !ok {
		return Entry{}, false
	}
	e := Entry{Rates: make(map[string]float64, len(idx.rates))}
	if idx.pop >= 0 {
		p, _ := idx.t.Int(r, idx.pop)
		e.Population = int(p)
	}
	for _, rc := range idx.rates {
		if v, ok := idx.t.Float(r, rc.col); ok {
			e.Rates[rc.name] = v
		}
	}
	return e, true
}

func (idx *Index) row(insee string) (int, bool) {
	if idx == nil {
		return 0, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return 0, false
	}
	return idx.t.Row(insee)
}

// Level returns the social-distress RiskFlag for the given INSEE. It
// returns RiskUnknown when the commune is absent from the dataset or when
// per-inhabitant rates are inflated (arrondissement-split cities such as
// Paris/Lyon/Marseille: see classifyRisk documentation).
func (idx *Index) Level(insee string) RiskFlag {
	if idx == nil || hasInflatedPerInhabitantRates(insee) {
		return RiskUnknown
	}
	r, ok := idx.row(insee)
	if !ok {
		return RiskUnknown
	}
	return classifyRates(func(name string) (float64, bool) {
		c := -1
		switch name {
		case "drug_trafficking":
			c = idx.dt
		case "violence_outside_family":
			c = idx.vof
		case "robbery_unarmed":
			c = idx.ru
		}
		if c < 0 {
			return 0, false
		}
		return idx.t.Float(r, c)
	})
}

// Count returns the number of communes with at least one indicator
// populated.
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

// parseIndex opens an artifact read from r, for Validate and tests. It
// copies the bytes; Load reads the embedded copy in place.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}
