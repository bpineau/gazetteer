package catnat

import (
	_ "embed"
	"fmt"
	"io"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/catnat.fxt
var embedded string

const processedName = "catnat.fxt"

// set binds the embedded aggregate to its upstream GASPAR export.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

// processed is the content of the artifact: per-commune CatNat aggregates plus
// the reference vintage the recent window is measured against. It is stored
// as a table (helpers/fixtab) with the vintage as metadata.
type processed struct {
	RefYear     int     `json:"ref_year"`
	WindowYears int     `json:"window_years"`
	Communes    []Entry `json:"communes"`
}

// Entry is one commune's aggregated CatNat history.
type Entry struct {
	INSEE    string `json:"insee"`
	Total    int    `json:"total"`
	Recent   int    `json:"recent"`
	LastYear int    `json:"last_year"`
	Inond    int    `json:"inond,omitempty"`
	Sech     int    `json:"sech,omitempty"`
	Mvt      int    `json:"mvt,omitempty"`
	Temp     int    `json:"temp,omitempty"`
}

// Index is the lookup over the artifact, read in place.
type Index struct {
	rows        *fixtab.Rows[Entry]
	refYear     int
	windowYears int
}

// vintage is the metadata of the table.
type vintage struct {
	RefYear     int `json:"ref_year"`
	WindowYears int `json:"window_years"`
}

// Lookup returns the aggregate for a commune, or (zero, false) when absent.
func (idx *Index) Lookup(insee string) (Entry, bool) {
	if idx == nil {
		return Entry{}, false
	}
	return idx.rows.Lookup(insee)
}

// Count reports how many communes the index covers.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rows.Len()
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton lookup index, resolving the artifact from dir (the
// datadir) with a fallback to the embedded snapshot, parsed on first call. The
// dir from the first call wins for the process lifetime. A missing
// (non-embedded) artifact yields an empty index rather than an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	var v vintage
	rows, err := fixtab.OpenIndex[Entry](data, &v)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	return &Index{rows: rows, refYear: v.RefYear, windowYears: v.WindowYears}, nil
}

// parseIndex opens an artifact read from r, for Validate and tests.
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// encodeTable writes p as the artifact.
func encodeTable(w io.Writer, p processed) error {
	rows := make(map[string]Entry, len(p.Communes))
	for _, c := range p.Communes {
		rows[c.INSEE] = c
	}
	return fixtab.EncodeIndex(w, 5, vintage{RefYear: p.RefYear, WindowYears: p.WindowYears}, rows)
}
