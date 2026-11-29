package nuisances

import (
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"math"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/geodist"
)

//go:embed data/nuisances.fxt
var embedded string

const processedName = "nuisances.fxt"

// set binds the embedded grid snapshot to its Opendatasoft upstream.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

// cell is one 500 m grid cell: its centre and nuisance reading.
type cell struct {
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
	Nuis int     `json:"nuis"`
	PNE  bool    `json:"pne,omitempty"`
}

// processed is the embedded artifact: the full IDF grid.
type processed struct {
	Cells []cell `json:"cells"`
}

// bucketDeg is the spatial-hash bucket size in degrees (~1 km). The 3×3-bucket
// search in nearest is correct only while one bucket is wider than the search
// radius: a bucket spans ≥ ~725 m of longitude even at the grid's northern edge
// (lat 49.24°) and ~1.1 km of latitude, both comfortably above MaxCellMeters
// (400 m), so the nearest centre is always within ±1 bucket. If MaxCellMeters
// ever exceeds that narrowest bucket width, widen the neighbourhood accordingly.
const bucketDeg = 0.01

type bucketKey struct{ a, b int }

func keyFor(lat, lon float64) bucketKey {
	return bucketKey{int(math.Floor(lat / bucketDeg)), int(math.Floor(lon / bucketDeg))}
}

// Index is the spatial lookup built from the grid.
type Index struct {
	// rows are keyed by bucketPrefix and the cell's rank in its bucket, so
	// the cells of a bucket are contiguous and in their artifact order.
	rows *fixtab.Rows[cell]
}

// bucketPrefix is the key prefix of the cells of bucket k: its two
// coordinates, offset to stay positive, on six digits each.
func bucketPrefix(k bucketKey) string {
	return fmt.Sprintf("%06d%06d", k.a+500_000, k.b+500_000)
}

// encodeTable writes p as the artifact table.
func encodeTable(w io.Writer, p processed) error {
	rank := map[bucketKey]int{}
	rows := make(map[string]cell, len(p.Cells))
	for _, c := range p.Cells {
		k := keyFor(c.Lat, c.Lon)
		rows[fmt.Sprintf("%s%06d", bucketPrefix(k), rank[k])] = c
		rank[k]++
	}
	return fixtab.EncodeRows(w, 18, "", rows)
}

// newIndex builds an Index from cells, for tests.
func newIndex(cells []cell) *Index {
	var buf bytes.Buffer
	if err := encodeTable(&buf, processed{Cells: cells}); err != nil {
		panic(err)
	}
	idx, err := parseTable(buf.String())
	if err != nil {
		panic(err)
	}
	return idx
}

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	rows, err := fixtab.OpenRows[cell](data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	return &Index{rows: rows}, nil
}

// Count reports the number of cells in the grid.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.rows.Len()
}

// nearest returns the grid cell whose centre is closest to (lat, lon) within
// maxM metres, and that distance. ok is false when the point is outside the
// grid (no cell within maxM). See bucketDeg for the ±1-bucket correctness
// invariant.
func (idx *Index) nearest(lat, lon, maxM float64) (cell, float64, bool) {
	if idx == nil {
		return cell{}, 0, false
	}
	k := keyFor(lat, lon)
	best := math.MaxFloat64
	var bestCell cell
	found := false
	for da := -1; da <= 1; da++ {
		for db := -1; db <= 1; db++ {
			lo, hi := idx.rows.Prefix(bucketPrefix(bucketKey{k.a + da, k.b + db}))
			for i := lo; i < hi; i++ {
				c := idx.rows.At(i)
				d := geodist.MetersBetween(lat, lon, c.Lat, c.Lon)
				if d < best {
					best, bestCell, found = d, c, true
				}
			}
		}
	}
	if !found || best > maxM {
		return cell{}, 0, false
	}
	return bestCell, best, true
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton grid index, resolving the artifact from dir (the
// datadir) with a fallback to the embedded snapshot, parsed on first call. A
// missing (non-embedded) artifact yields an empty index rather than an error.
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
