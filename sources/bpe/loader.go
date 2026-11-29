package bpe

import (
	"embed"
	"encoding/json"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/columnar"
)

//go:embed data/bpe_communes.json.gz
var embedFS embed.FS

// set binds the embedded extract to the datadir/refresh pipeline. Refresh
// downloads the INSEE BPE ZIP, rebuilds the curated per-commune bucket
// vectors via transform, and validates them before publishing; Open
// resolves datadir > embed.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     embedFS,
	Processed: dataset.File{Name: "bpe_communes.json.gz"},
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

// file is the processed artifact: one bucket-count map per commune.
type file struct {
	Meta     Meta                      `json:"meta"`
	Communes map[string]map[Bucket]int `json:"communes"`
}

// Index is the per-INSEE lookup index. Its counts sit in one table rather
// than a map per commune, which would weigh several times more.
type Index struct {
	Meta Meta

	counts *columnar.Table[Bucket, int]
}

// NewIndex builds an Index from per-commune bucket counts, for instance to
// inject a stub through Options.Index. The counts are copied.
func NewIndex(meta Meta, communes map[string]map[Bucket]int) *Index {
	return &Index{Meta: meta, counts: columnar.New(communes)}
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
	return idx.counts.Lookup(insee)
}

// Count returns the number of communes in the embedded subset.
func (idx *Index) Count() int {
	if idx == nil {
		return 0
	}
	return idx.counts.Len()
}

// MarshalJSON encodes the Index in the shape of the processed artifact.
func (idx Index) MarshalJSON() ([]byte, error) {
	f := file{Meta: idx.Meta, Communes: make(map[string]map[Bucket]int, idx.Count())}
	for insee, counts := range idx.counts.All() {
		f.Communes[insee] = counts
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
