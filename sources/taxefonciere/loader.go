package taxefonciere

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

// The two embedded tables, read in place.
var (
	//go:embed data/taxe_fonciere_ratios.fxt
	embeddedV1 string
	//go:embed data/fiscalite_locale.fxt
	embeddedV2 string
)

// This Source ships two embedded artifacts (V1 legacy ratios + V2 DGFiP
// voted rates); each is its own dataset.Set so the datadir override and the
// refresh tooling operate per file. Both are refreshable from their
// data.economie.gouv.fr Opendatasoft exports (see transform.go).
var (
	setV1 = dataset.Set{
		Source:    Name,
		Version:   Version,
		Embed:     dataset.InPlace{Name: "taxe_fonciere_ratios.fxt", Data: embeddedV1},
		Processed: dataset.File{Name: "taxe_fonciere_ratios.fxt"},
		Raw:       []dataset.File{{Name: rawV1Name, URL: rawV1URL}},
		Transform: transformV1,
		Validate:  validateV1,
	}
	setV2 = dataset.Set{
		Source:    Name,
		Version:   Version,
		Embed:     dataset.InPlace{Name: "fiscalite_locale.fxt", Data: embeddedV2},
		Processed: dataset.File{Name: "fiscalite_locale.fxt"},
		Raw:       []dataset.File{{Name: rawV2Name, URL: rawV2URL}},
		Transform: transformV2,
		Validate:  validateV2,
	}
)

// V1Meta describes the V1 artifact.
type V1Meta struct {
	Source string `json:"source"`
	Unit   string `json:"unit"`
	Note   string `json:"note"`
}

// V1Index carries the per-commune and dept-fallback "valeur locative
// cadastrale" ratios sourced from the DGFiP "Tarifs des locaux
// d'habitation" dataset (legacy). The value stored is EUR/m² (annual)
// representing TF dûe par m² après abattement. The communes are read in
// place from the embedded table (helpers/fixtab).
type V1Index struct {
	Meta         V1Meta
	DeptFallback map[string]float64

	communes *fixtab.Rows[v1Row]
}

type v1Row struct{ VL float64 }

// v1KeyWidth fits the INSEE codes, and the 130 six-character overseas codes the
// upstream V1 export carries, which no INSEE lookup can reach.
const v1KeyWidth = 6

// v1File is the JSON shape of a V1Index; the table's metadata is the same
// shape without the communes.
type v1File struct {
	Meta         V1Meta             `json:"meta"`
	Communes     map[string]float64 `json:"communes,omitempty"`
	DeptFallback map[string]float64 `json:"dept_fallback"`
}

// NewV1Index builds a V1Index from Go values, for instance to inject a stub
// through Options.Index. It panics when a commune code is longer than
// v1KeyWidth bytes.
func NewV1Index(meta V1Meta, communes, deptFallback map[string]float64) *V1Index {
	rows := make(map[string]v1Row, len(communes))
	for insee, v := range communes {
		rows[insee] = v1Row{v}
	}
	t, err := fixtab.NewIndex(v1KeyWidth, v1File{Meta: meta, DeptFallback: deptFallback}, rows)
	if err != nil {
		panic(err)
	}
	return &V1Index{Meta: meta, DeptFallback: deptFallback, communes: t}
}

func encodeV1(w io.Writer, f v1File) error {
	rows := make(map[string]v1Row, len(f.Communes))
	for insee, v := range f.Communes {
		rows[insee] = v1Row{v}
	}
	return fixtab.EncodeIndex(w, v1KeyWidth, v1File{Meta: f.Meta, DeptFallback: f.DeptFallback}, rows)
}

func parseV1(data string) (*V1Index, error) {
	var f v1File
	t, err := fixtab.OpenIndex[v1Row](data, &f)
	if err != nil {
		return nil, fmt.Errorf("taxefonciere: v1: %w", err)
	}
	return &V1Index{Meta: f.Meta, DeptFallback: f.DeptFallback, communes: t}, nil
}

// MarshalJSON encodes the V1Index in its JSON shape.
func (idx V1Index) MarshalJSON() ([]byte, error) {
	f := v1File{Meta: idx.Meta, DeptFallback: idx.DeptFallback, Communes: map[string]float64{}}
	for insee, r := range idx.communes.All() {
		f.Communes[insee] = r.VL
	}
	return json.Marshal(f)
}

// UnmarshalJSON decodes the JSON shape of a V1Index.
func (idx *V1Index) UnmarshalJSON(b []byte) error {
	var f v1File
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *NewV1Index(f.Meta, f.Communes, f.DeptFallback)
	return nil
}

// V2Entry carries the voted TFPB rate and the TEOM rate for a single
// commune (or department fallback). Both rates are expressed in percent
// of the valeur locative cadastrale and are typically in the
// 20-55 % band for TFPB and 5-20 % band for TEOM.
type V2Entry struct {
	TFPBPct float64 `json:"tfpb_pct,omitempty"`
	TEOMPct float64 `json:"teom_pct,omitempty"`
}

// V2Meta describes the V2 artifact, including the per-m² VLC tariff proxy
// and the abattement percentage used by the V2 estimator.
type V2Meta struct {
	Source            string  `json:"source"`
	DownloadedAt      string  `json:"downloaded_at"`
	DataYear          int     `json:"data_year"`
	RowCountCommunes  int     `json:"row_count_communes"`
	RowCountDepts     int     `json:"row_count_depts"`
	Note              string  `json:"note"`
	VLCTariffEURPerM2 float64 `json:"vlc_tariff_eur_per_m2_year"`
	VLCAbattement     float64 `json:"vlc_abattement"`
}

// V2Index carries the DGFiP "Fiscalité locale des particuliers"
// (exercice 2025) voted taxes per commune INSEE, with a dept-median
// fallback when the commune is missing. The communes are read in place
// from the embedded table (helpers/fixtab).
type V2Index struct {
	Meta         V2Meta
	DeptFallback map[string]V2Entry

	communes *fixtab.Rows[V2Entry]
}

// v2File is the JSON shape of a V2Index; the table's metadata is the same
// shape without the communes.
type v2File struct {
	Meta         V2Meta             `json:"meta"`
	Communes     map[string]V2Entry `json:"communes,omitempty"`
	DeptFallback map[string]V2Entry `json:"dept_fallback"`
}

// NewV2Index builds a V2Index from Go values, for instance to inject a stub
// through Options.Index. It panics when a commune code is not 5 bytes long.
func NewV2Index(meta V2Meta, communes, deptFallback map[string]V2Entry) *V2Index {
	t, err := fixtab.NewIndex(5, v2File{Meta: meta, DeptFallback: deptFallback}, communes)
	if err != nil {
		panic(err)
	}
	return &V2Index{Meta: meta, DeptFallback: deptFallback, communes: t}
}

func encodeV2(w io.Writer, f v2File) error {
	return fixtab.EncodeIndex(w, 5, v2File{Meta: f.Meta, DeptFallback: f.DeptFallback}, f.Communes)
}

func parseV2(data string) (*V2Index, error) {
	var f v2File
	t, err := fixtab.OpenIndex[V2Entry](data, &f)
	if err != nil {
		return nil, fmt.Errorf("taxefonciere: v2: %w", err)
	}
	return &V2Index{Meta: f.Meta, DeptFallback: f.DeptFallback, communes: t}, nil
}

// MarshalJSON encodes the V2Index in its JSON shape.
func (idx V2Index) MarshalJSON() ([]byte, error) {
	return json.Marshal(v2File{Meta: idx.Meta, DeptFallback: idx.DeptFallback, Communes: maps.Collect(idx.communes.All())})
}

// UnmarshalJSON decodes the JSON shape of a V2Index.
func (idx *V2Index) UnmarshalJSON(b []byte) error {
	var f v2File
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*idx = *NewV2Index(f.Meta, f.Communes, f.DeptFallback)
	return nil
}

// Index bundles both V1 (legacy ratio) and V2 (DGFiP taux votés)
// datasets. The Source consults V2 first and falls back to V1 only
// when V2 returns no signal at all.
type Index struct {
	V1 *V1Index
	V2 *V2Index
}

var (
	indexOnce  sync.Once
	indexCache *Index
	indexErr   error
)

// Load returns the singleton lookup index, resolving both processed
// artifacts from dir (the datadir) with a fallback to the embedded copies
// and parsing them on first call. The dir from the first call wins for the
// process lifetime. A missing (non-embedded) artifact yields an empty
// sub-index rather than an error.
func Load(dir string) (*Index, error) {
	indexOnce.Do(func() {
		v1, err := loadV1(dir)
		if err != nil {
			indexErr = err
			return
		}
		v2, err := loadV2(dir)
		if err != nil {
			indexErr = err
			return
		}
		indexCache = &Index{V1: v1, V2: v2}
	})
	return indexCache, indexErr
}

func loadV1(dir string) (*V1Index, error) {
	data, err := setV1.ReadString(dir)
	if errors.Is(err, dataset.ErrUnavailable) {
		return &V1Index{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("taxefonciere: open taxe_fonciere_ratios: %w", err)
	}
	return parseV1(data)
}

func loadV2(dir string) (*V2Index, error) {
	data, err := setV2.ReadString(dir)
	if errors.Is(err, dataset.ErrUnavailable) {
		idx := &V2Index{}
		applyV2Defaults(&idx.Meta)
		return idx, nil
	}
	if err != nil {
		return nil, fmt.Errorf("taxefonciere: open fiscalite_locale: %w", err)
	}
	idx, err := parseV2(data)
	if err != nil {
		return nil, err
	}
	applyV2Defaults(&idx.Meta)
	return idx, nil
}

// applyV2Defaults backstops the VLC tariff + abattement when the upstream
// extract omits them, keeping the V2 estimator usable.
func applyV2Defaults(m *V2Meta) {
	if m.VLCTariffEURPerM2 <= 0 {
		// Default backstop: 90 €/m²/an matches the national median
		// VLC moyenne cited in the DGFiP "Tarifs des locaux
		// d'habitation" notice (residential cats 4-6).
		m.VLCTariffEURPerM2 = 90.0
	}
	if m.VLCAbattement <= 0 {
		m.VLCAbattement = 0.5 // CGI art. 1388.
	}
}

// LookupV1 returns the V1 EUR/m² ratio for the commune (or dept
// median). The `usedFallback` flag flips true on a dept fallback.
// `ok` is false when even the dept is missing (DOM-TOM, Mayotte).
func (idx *V1Index) LookupV1(insee string) (vl float64, usedFallback bool, ok bool) {
	if idx == nil {
		return 0, false, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return 0, false, false
	}
	if r, hit := idx.communes.Lookup(insee); hit {
		return r.VL, false, true
	}
	dept := deptFromInsee(insee)
	if dept == "" {
		return 0, false, false
	}
	if v, hit := idx.DeptFallback[dept]; hit {
		return v, true, true
	}
	return 0, false, false
}

// LookupV2 returns the (TFPB, TEOM) couple for the commune, falling back
// to the department median when the commune is missing or carries no voted
// TFPB rate (TFPBPct <= 0; since 2021 no French commune has a 0 % global
// TFPB rate, so 0 always means absent). On a partial commune hit (TEOM
// present, TFPB absent), the commune's own TEOM is preserved alongside the
// department median TFPB and usedFallback is true.
func (idx *V2Index) LookupV2(insee string) (entry V2Entry, usedFallback bool, ok bool) {
	if idx == nil {
		return V2Entry{}, false, false
	}
	insee = strings.TrimSpace(insee)
	if insee == "" {
		return V2Entry{}, false, false
	}
	var communeTEOM float64
	if v, hit := idx.communes.Lookup(insee); hit {
		if v.TFPBPct > 0 {
			return v, false, true
		}
		communeTEOM = v.TEOMPct
	}
	dept := deptFromInsee(insee)
	if dept == "" {
		return V2Entry{}, false, false
	}
	if v, hit := idx.DeptFallback[dept]; hit && v.TFPBPct > 0 {
		if communeTEOM > 0 {
			v.TEOMPct = communeTEOM
		}
		return v, true, true
	}
	return V2Entry{}, false, false
}

// CountCommunesV1 returns the number of communes in the V1 index.
func (idx *V1Index) CountCommunesV1() int {
	if idx == nil {
		return 0
	}
	return idx.communes.Len()
}

// CountCommunesV2 returns the number of communes in the V2 index.
func (idx *V2Index) CountCommunesV2() int {
	if idx == nil {
		return 0
	}
	return idx.communes.Len()
}

// CountDeptsV1 returns the number of departments in the V1 fallback.
func (idx *V1Index) CountDeptsV1() int {
	if idx == nil {
		return 0
	}
	return len(idx.DeptFallback)
}

// CountDeptsV2 returns the number of departments in the V2 fallback.
func (idx *V2Index) CountDeptsV2() int {
	if idx == nil {
		return 0
	}
	return len(idx.DeptFallback)
}

// deptFromInsee extracts the dept code from an INSEE commune code.
// Corsica uses 2A / 2B (2-char dept). DOM-TOM use 3-digit (971..976).
// Métropole uses 2-digit (01..95).
func deptFromInsee(insee string) string {
	if len(insee) < 2 {
		return ""
	}
	if strings.HasPrefix(insee, "2A") || strings.HasPrefix(insee, "2B") {
		return insee[:2]
	}
	if strings.HasPrefix(insee, "97") || strings.HasPrefix(insee, "98") {
		if len(insee) >= 3 {
			return insee[:3]
		}
		return insee[:2]
	}
	return insee[:2]
}
