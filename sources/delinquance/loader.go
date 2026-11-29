package delinquance

import (
	"embed"
	"encoding/json"
	"io"

	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/columnar"
)

//go:embed data/delinquance_communes.json.gz
var embedFS embed.FS

// set binds the embedded extract to the datadir/refresh pipeline. Refresh
// downloads the upstream SSMSI commune CSV and rebuilds the gzipped JSON
// index via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     embedFS,
	Processed: dataset.File{Name: "delinquance_communes.json.gz"},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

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

// file is the processed artifact: one rate map per commune.
type file struct {
	Meta     Meta             `json:"meta"`
	Communes map[string]Entry `json:"communes"`
}

// Index is the per-INSEE lookup index. Its rates sit in one table rather than
// a map per commune, which would weigh several times more.
type Index struct {
	Meta Meta

	rates *columnar.Table[string, float64]
	// population is indexed by the row number of rates.
	population []int
}

// NewIndex builds an Index from per-commune entries, for instance to inject a
// stub through Options.Index. The entries are copied.
func NewIndex(meta Meta, communes map[string]Entry) *Index {
	rates := make(map[string]map[string]float64, len(communes))
	for insee, e := range communes {
		rates[insee] = e.Rates
	}
	idx := &Index{Meta: meta, rates: columnar.New(rates), population: make([]int, len(communes))}
	for insee, e := range communes {
		r, _ := idx.rates.Row(insee)
		idx.population[r] = e.Population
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

// parseIndex decodes the gzipped JSON extract into an Index.
func parseIndex(r io.Reader) (*Index, error) {
	f, err := dataset.ReadGzJSON[file](r, Name)
	if err != nil {
		return nil, err
	}
	return NewIndex(f.Meta, f.Communes), nil
}

// Lookup returns the entry for the given INSEE, with a Rates map the caller
// owns. `ok` is false when the commune is absent (rare: typically the smallest
// communes, with every indicator masked by the secret-statistique rule).
func (idx *Index) Lookup(insee string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return Entry{}, false
	}
	r, ok := idx.rates.Row(insee)
	if !ok {
		return Entry{}, false
	}
	return Entry{Population: idx.population[r], Rates: idx.rates.At(r)}, true
}

// Level returns the social-distress RiskFlag for the given INSEE. It
// returns RiskUnknown when the commune is absent from the dataset or when
// per-inhabitant rates are inflated (arrondissement-split cities such as
// Paris/Lyon/Marseille — see classifyRisk documentation).
func (idx *Index) Level(insee string) RiskFlag {
	if idx == nil {
		return RiskUnknown
	}
	if hasInflatedPerInhabitantRates(insee) {
		return RiskUnknown
	}
	r, ok := idx.rates.Row(strings.TrimSpace(insee))
	if !ok {
		return RiskUnknown
	}
	return classifyRates(func(name string) (float64, bool) { return idx.rates.Get(r, name) })
}

// Count returns the number of communes with at least one indicator
// populated.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rates.Len()
}

// MarshalJSON encodes the Index in the shape of the processed artifact.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]Entry, idx.Count())}
	for insee, rates := range idx.rates.All() {
		r, _ := idx.rates.Row(insee)
		f.Communes[insee] = Entry{Population: idx.population[r], Rates: rates}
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
