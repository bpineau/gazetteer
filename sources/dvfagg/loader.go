package dvfagg

import (
	_ "embed"
	"fmt"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/dvf_communes.fxt
var embedded string

const embedName = "dvf_communes.fxt"

// dvfRow is the flat fixed-width record stored in dvf_communes.fxt (helpers/fixtab).
type dvfRow struct {
	Dept                  string
	N                     int
	NSmall                int
	PriceP25EURM2         float64
	PriceMedianEURM2      float64
	PriceP75EURM2         float64
	PriceMedianSmallEURM2 float64
}

func (r dvfRow) toResult() Result {
	return Result{
		Dept:                  r.Dept,
		N:                     r.N,
		NSmall:                r.NSmall,
		PriceP25EURM2:         r.PriceP25EURM2,
		PriceMedianEURM2:      r.PriceMedianEURM2,
		PriceP75EURM2:         r.PriceP75EURM2,
		PriceMedianSmallEURM2: r.PriceMedianSmallEURM2,
	}
}

func fromResult(r Result) dvfRow {
	return dvfRow{
		Dept:                  r.Dept,
		N:                     r.N,
		NSmall:                r.NSmall,
		PriceP25EURM2:         r.PriceP25EURM2,
		PriceMedianEURM2:      r.PriceMedianEURM2,
		PriceP75EURM2:         r.PriceP75EURM2,
		PriceMedianSmallEURM2: r.PriceMedianSmallEURM2,
	}
}

// theSet is the single refreshable dataset this source owns.
func newSet() dataset.Set {
	return dataset.Set{
		Source:    Name,
		Version:   Version,
		Embed:     dataset.InPlace{Name: embedName, Data: embedded},
		Processed: dataset.File{Name: embedName},
		Raw:       rawFiles(),
		Transform: transform,
		Validate:  validate,
		// The embedded aggregate covers geo-dvf 2023-2025 sales (built before
		// the v5 distinct-locals rule, which applies at the next refresh).
		// geo-dvf publishes a full year annually; update Vintage on every
		// refresh together with years in transform.go.
		Vintage:               "2025-12",
		ExpectedCadenceMonths: 12,
	}
}

var theSet = newSet()

// Index is the in-memory INSEE -> aggregate lookup, read in place from the
// embedded fixtab table without decoding rows onto the heap.
type Index struct {
	rows *fixtab.Rows[dvfRow]
	// dataThrough is the last month (YYYY-MM) whose sales the loaded copy
	// may include; see DataThrough.
	dataThrough string
}

// newIndex builds an Index from Go values for tests. Returns an error when a
// commune code is empty, longer than 5 bytes, or contains a NUL byte.
func newIndex(byINSEE map[string]Result) (*Index, error) {
	rows := make(map[string]dvfRow, len(byINSEE))
	for k, r := range byINSEE {
		rows[k] = fromResult(r)
	}
	t, err := fixtab.NewRows(5, "", rows)
	if err != nil {
		return nil, fmt.Errorf("dvfagg: build index: %w", err)
	}
	return &Index{rows: t}, nil
}

// DataThrough returns the last month (YYYY-MM) whose sales the loaded
// aggregate may include: the embedded copy's declared vintage, or the end
// of the refresh window (the last of the geo-dvf years) for a copy
// refreshed into the datadir. An index built without Load reports the
// embedded vintage.
func (idx *Index) DataThrough() string {
	if idx == nil || idx.dataThrough == "" {
		return theSet.Vintage
	}
	return idx.dataThrough
}

// Lookup returns the commune aggregate, or (zero, false).
func (idx *Index) Lookup(insee string) (Result, bool) {
	if idx == nil || idx.rows == nil {
		return Result{}, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return Result{}, false
	}
	r, ok := idx.rows.Lookup(insee)
	if !ok {
		return Result{}, false
	}
	return r.toResult(), true
}

// Codes returns the sorted list of INSEE codes that have price data.
func (idx *Index) Codes() []string {
	if idx == nil || idx.rows == nil {
		return nil
	}
	out := make([]string, 0, idx.rows.Len())
	for k := range idx.rows.All() {
		out = append(out, k)
	}
	return out
}

// Count returns the number of communes in the index (tests/tools).
func (idx *Index) Count() int {
	if idx == nil || idx.rows == nil {
		return 0
	}
	return idx.rows.Len()
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the table from dir (datadir)
// with embedded fallback. Sticky: first call's dir and error win.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(theSet, dir, func(data string) (*Index, error) {
		idx, err := parseTable(data)
		if err == nil {
			idx.dataThrough = dataThroughFor(dir)
		}
		return idx, err
	})
}

// dataThroughFor is the last month the copy Load reads from dir covers: a
// datadir copy was built from the current refresh window (years), the
// embedded one is the declared Vintage.
func dataThroughFor(dir string) string {
	if origin, err := theSet.Resolve(dir); err == nil && origin == dataset.OriginDatadir {
		return years[len(years)-1] + "-12"
	}
	return theSet.Vintage
}

func parseTable(data string) (*Index, error) {
	rows, err := fixtab.OpenRows[dvfRow](data)
	if err != nil {
		return nil, fmt.Errorf("dvfagg: %w", err)
	}
	return &Index{rows: rows}, nil
}

func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}
