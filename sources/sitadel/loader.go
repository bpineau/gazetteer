package sitadel

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/sitadel.fxt
var embedded string

const processedName = "sitadel.fxt"

// set binds the embedded SDES Sitadel extract to the datadir/refresh
// pipeline. Refresh downloads the latest DIDO millésime (CSV + metadata) and
// rebuilds the fixtab table via transform.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Raw: []dataset.File{
		{Name: rawName, URL: rawURL},
		{Name: rawMetaName, URL: rawMetaURL},
	},
	Transform: transform,
	Validate:  validate,
}

// missing is the sentinel stored in a per-year array for a BLANK upstream
// cell (no data for that measure that year - distinct from a real 0).
const missing = -1

// Entry is one commune's compact per-year construction record. The three
// slices are parallel and aligned to YearStart: index i is the year
// YearStart+i. A cell of `missing` (-1) means the upstream value was blank
// (no data), which is kept distinct from a real 0.
type Entry struct {
	// YearStart is the year of index 0 in the slices below.
	YearStart int `json:"y0"`
	// Auth is "Tous Logements" LOG_AUT (dwellings authorised) per year.
	Auth []int `json:"a"`
	// Started is "Tous Logements" LOG_COM (dwellings started) per year;
	// `missing` for a blank cell (e.g. the provisional final millésime).
	Started []int `json:"s"`
	// CollAuth is "Collectif" LOG_AUT (apartment dwellings authorised) per
	// year; `missing` for a blank cell.
	CollAuth []int `json:"c"`
}

// Meta carries the manifest metadata for the embedded extract.
type Meta struct {
	Source           string `json:"source"`
	DataMillesime    string `json:"data_millesime"`
	RowCountCommunes int    `json:"row_count_communes"`
	Note             string `json:"note,omitempty"`
}

// sitadelRow is the flat fixed-width record stored in sitadel.fxt. Data holds
// the varint-packed parallel series (len N, then N Auth, N Started, N CollAuth).
type sitadelRow struct {
	YearStart int
	Data      string
}

// Index is the per-INSEE lookup index, read in place from sitadel.fxt without
// decoding per-commune series onto the heap.
type Index struct {
	Meta Meta
	rows *fixtab.Rows[sitadelRow]
}

// newIndex builds an in-memory fixtab-backed Index for tests.
func newIndex(meta Meta, communes map[string]Entry) (*Index, error) {
	var buf bytes.Buffer
	if err := encodeTable(&buf, meta, communes); err != nil {
		return nil, err
	}
	return parseTable(buf.String())
}

// encodeSeries packs Auth, Started, CollAuth (of equal length) as uvarint(N)
// followed by 3*N zigzag varints.
func encodeSeries(e Entry) (string, error) {
	n := len(e.Auth)
	if len(e.Started) != n || len(e.CollAuth) != n {
		return "", fmt.Errorf("sitadel: mismatched series lengths (%d/%d/%d)", len(e.Auth), len(e.Started), len(e.CollAuth))
	}
	buf := make([]byte, 0, 1+3*n*2)
	buf = binary.AppendUvarint(buf, uint64(n))
	for _, v := range e.Auth {
		buf = binary.AppendVarint(buf, int64(v))
	}
	for _, v := range e.Started {
		buf = binary.AppendVarint(buf, int64(v))
	}
	for _, v := range e.CollAuth {
		buf = binary.AppendVarint(buf, int64(v))
	}
	return string(buf), nil
}

// decodeSeries unpacks a sitadelRow into an Entry.
func decodeSeries(r sitadelRow) (Entry, error) {
	b := []byte(r.Data)
	u, k := binary.Uvarint(b)
	if k <= 0 || u > 1000 {
		return Entry{}, errors.New("sitadel: corrupt series length")
	}
	n := int(u)
	b = b[k:]
	readInts := func() ([]int, error) {
		out := make([]int, n)
		for i := range n {
			v, m := binary.Varint(b)
			if m <= 0 {
				return nil, errors.New("sitadel: truncated series varint")
			}
			out[i] = int(v)
			b = b[m:]
		}
		return out, nil
	}
	auth, err := readInts()
	if err != nil {
		return Entry{}, err
	}
	started, err := readInts()
	if err != nil {
		return Entry{}, err
	}
	coll, err := readInts()
	if err != nil {
		return Entry{}, err
	}
	if len(b) != 0 {
		return Entry{}, errors.New("sitadel: trailing bytes in series")
	}
	return Entry{
		YearStart: r.YearStart,
		Auth:      auth,
		Started:   started,
		CollAuth:  coll,
	}, nil
}

func encodeTable(dst io.Writer, meta Meta, communes map[string]Entry) error {
	rows := make(map[string]sitadelRow, len(communes))
	for insee, e := range communes {
		packed, err := encodeSeries(e)
		if err != nil {
			return fmt.Errorf("%s: %w", insee, err)
		}
		rows[insee] = sitadelRow{YearStart: e.YearStart, Data: packed}
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("sitadel: marshal meta: %w", err)
	}
	return fixtab.EncodeRows(dst, 5, string(metaBytes), rows)
}

func parseTable(data string) (*Index, error) {
	rows, err := fixtab.OpenRows[sitadelRow](data)
	if err != nil {
		return nil, fmt.Errorf("sitadel: %w", err)
	}
	var meta Meta
	if m := rows.Meta(); m != "" {
		if err := json.Unmarshal([]byte(m), &meta); err != nil {
			return nil, fmt.Errorf("sitadel: metadata: %w", err)
		}
	}
	return &Index{Meta: meta, rows: rows}, nil
}

var lazyIndex dataset.Lazy[Index]

// Load returns the singleton index, resolving the processed artifact from dir
// (the datadir) with a fallback to the embedded copy, and opening it in place
// on first call. Subsequent calls are constant-time and ignore dir - the dir
// from the first call wins for the process lifetime. A dataset that is neither
// in the datadir nor embedded yields an empty index (graceful degradation),
// not an error.
func Load(dir string) (*Index, error) {
	return lazyIndex.LoadString(set, dir, parseTable)
}

// parseIndex opens a sitadel.fxt artifact read from r (for Validate and tests).
func parseIndex(r io.Reader) (*Index, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseTable(string(b))
}

// Lookup returns the entry for the given INSEE. `ok` is false when the commune
// is absent. The caller is responsible for folding Paris/Lyon/Marseille
// arrondissements onto their parent commune before calling.
func (idx *Index) Lookup(insee string) (Entry, bool) {
	if idx == nil || idx.rows == nil {
		return Entry{}, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return Entry{}, false
	}
	r, ok := idx.rows.Lookup(insee)
	if !ok {
		return Entry{}, false
	}
	e, err := decodeSeries(r)
	if err != nil {
		return Entry{}, false
	}
	return e, true
}

// Count returns the number of communes in the loaded extract.
func (idx *Index) Count() int {
	if idx == nil || idx.rows == nil {
		return 0
	}
	return idx.rows.Len()
}
