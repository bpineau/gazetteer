package bpe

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

//go:embed data/bpe_communes.fxt
var embedded string

const processedName = "bpe_communes.fxt"

// set binds the embedded extract to the datadir/refresh pipeline. Refresh
// downloads the INSEE BPE ZIP, rebuilds the curated per-commune bucket
// vectors via transform, and validates them before publishing; Open
// resolves datadir > embed.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
	Transform: transform,
	Validate:  validate,
}

// Meta carries the manifest metadata for the embedded extract.
type Meta struct {
	Source           string         `json:"source"`
	ReferenceDate    string         `json:"reference_date"`
	RowCountCommunes int            `json:"row_count_communes"`
	BucketTotals     map[string]int `json:"bucket_totals,omitempty"`
	Note             string         `json:"note,omitempty"`
}

// file is the shape of the artifact before it is encoded as a table, and the
// JSON shape of an Index.
type file struct {
	Meta     Meta                      `json:"meta"`
	Communes map[string]map[Bucket]int `json:"communes"`
}

// Index is the per-INSEE lookup index. It reads the embedded table in place
// (helpers/fixtab), one column per bucket.
type Index struct {
	Meta Meta

	t       *fixtab.Table
	buckets []bucketColumn
}

type bucketColumn struct {
	bucket Bucket
	col    int
}

const bucketPrefix = "bucket:"

// NewIndex builds an Index from per-commune bucket counts, for instance to
// inject a stub through Options.Index. The counts are copied. It panics when a
// code is not 5 bytes long.
func NewIndex(meta Meta, communes map[string]map[Bucket]int) *Index {
	var buf bytes.Buffer
	if err := encodeTable(&buf, file{Meta: meta, Communes: communes}); err != nil {
		panic(err)
	}
	idx, err := parseTable(buf.String())
	if err != nil {
		panic(err)
	}
	return idx
}

// encodeTable writes f as the processed artifact: one Int column per bucket.
func encodeTable(w io.Writer, f file) error {
	names := map[Bucket]bool{}
	for _, counts := range f.Communes {
		for b := range counts {
			names[b] = true
		}
	}
	buckets := slices.Sorted(maps.Keys(names))
	cols := make([]fixtab.Column, len(buckets))
	for i, b := range buckets {
		cols[i] = fixtab.Column{Name: bucketPrefix + string(b), Kind: fixtab.Int}
	}
	rows := make(map[string][]fixtab.Value, len(f.Communes))
	for insee, counts := range f.Communes {
		row := make([]fixtab.Value, len(buckets))
		for i, b := range buckets {
			if n, ok := counts[b]; ok {
				row[i] = fixtab.I(int64(n))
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

// parseTable opens the artifact in place.
func parseTable(data string) (*Index, error) {
	t, err := fixtab.Open(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	idx := &Index{t: t}
	if err := json.Unmarshal([]byte(t.Meta()), &idx.Meta); err != nil {
		return nil, fmt.Errorf("%s: metadata: %w", Name, err)
	}
	for c := range t.Columns() {
		if name, ok := strings.CutPrefix(t.ColumnName(c), bucketPrefix); ok {
			idx.buckets = append(idx.buckets, bucketColumn{bucket: Bucket(name), col: c})
		}
	}
	return idx, nil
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

// Lookup returns the per-bucket counts map for the given INSEE, a new map
// the caller owns.
// `ok` is false when the commune is absent from the embedded subset
// (the commune has zero facilities in the curated buckets).
func (idx *Index) Lookup(insee string) (map[Bucket]int, bool) {
	if idx == nil {
		return nil, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return nil, false
	}
	r, ok := idx.t.Row(insee)
	if !ok {
		return nil, false
	}
	counts := make(map[Bucket]int, len(idx.buckets))
	for _, b := range idx.buckets {
		if n, ok := idx.t.Int(r, b.col); ok {
			counts[b.bucket] = int(n)
		}
	}
	return counts, true
}

// Count returns the number of communes in the embedded subset.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.t.Len()
}

// MarshalJSON encodes the Index as JSON: its metadata and one entry per code.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]map[Bucket]int, idx.Count())}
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
