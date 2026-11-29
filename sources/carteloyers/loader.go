package carteloyers

import (
	_ "embed"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"unique"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/frnorm"
)

// The typology tables, read in place.
var (
	//go:embed data/carte_loyers_appartement.fxt
	embeddedApartment string
	//go:embed data/carte_loyers_maison.fxt
	embeddedHouse string
	//go:embed data/carte_loyers_app12.fxt
	embeddedApt12 string
	//go:embed data/carte_loyers_app3.fxt
	embeddedApt3 string
)

// typologyFile binds one INRAE typology to its embedded table. Each file is
// an independent dataset.Set so the datadir override and refresh tooling
// operate per typology. Read-only until each Transform is reconstructed.
type typologyFile struct {
	typ Typology
	set dataset.Set
}

// newSet builds the refreshable Set for one typology: its embedded table,
// the upstream raw it is rebuilt from, and the shared transform.
func newSet(processed, embedded, rawName, rawURL string) dataset.Set {
	return dataset.Set{
		Source:    Name,
		Version:   Version,
		Embed:     dataset.InPlace{Name: processed, Data: embedded},
		Processed: dataset.File{Name: processed},
		Raw:       []dataset.File{{Name: rawName, URL: rawURL}},
		Transform: makeTransform(rawName),
		Validate:  validate,
	}
}

var fileSets = []typologyFile{
	{TypologyApartment, newSet("carte_loyers_appartement.fxt", embeddedApartment, "carte_loyers.raw.appartement.csv", urlAppartement)},
	{TypologyHouse, newSet("carte_loyers_maison.fxt", embeddedHouse, "carte_loyers.raw.maison.csv", urlMaison)},
	{TypologyApt12, newSet("carte_loyers_app12.fxt", embeddedApt12, "carte_loyers.raw.app12.csv", urlApt12)},
	{TypologyApt3, newSet("carte_loyers_app3.fxt", embeddedApt3, "carte_loyers.raw.app3.csv", urlApt3)},
}

// Row captures one INSEE × typology observation. Loyers are in
// EUR/m²/month, charges comprises (CC).
type Row struct {
	InseeCode    string
	Department   string
	LoyerMedCC   float64 // loypredm2 — médiane EUR/m²/mois CC
	LoyerLowerCC float64 // lwr_IPm2 — borne basse intervalle de prédiction
	LoyerUpperCC float64 // upr_IPm2 — borne haute intervalle de prédiction
	PredType     string  // "maille" (rare obs, mailled neighbours) | "commune" (≥ floor)
	NbObsCommune int     // nombre d'observations sur la commune
}

// All rows of a department usually share just two prediction labels.
// Interning this pair also detaches the strings from the CSV reader's record.
type labels struct {
	department, prediction string
}

type observation struct {
	labels               unique.Handle[labels]
	median, lower, upper float64
	count                int
}

type observations map[string]observation

func (rows observations) lookup(code string) (Row, bool) {
	r, ok := rows[code]
	if !ok {
		return Row{}, false
	}
	return r.row(code), true
}

func (r observation) row(code string) Row {
	l := r.labels.Value()
	return Row{
		InseeCode:    code,
		Department:   l.department,
		PredType:     l.prediction,
		LoyerMedCC:   r.median,
		LoyerLowerCC: r.lower,
		LoyerUpperCC: r.upper,
		NbObsCommune: r.count,
	}
}

// Index holds the lookup index for every typology. Each typology reads its
// embedded table in place (helpers/fixtab).
type Index struct {
	byTypology map[Typology]table
}

// table is one typology's artifact, with the index of each of its columns.
type table struct {
	t                                 *fixtab.Table
	med, lower, upper, count, dep, pt int
}

// The columns of a typology artifact.
var tableColumns = []fixtab.Column{
	{Name: "loypredm2", Kind: fixtab.Float},
	{Name: "lwr_IPm2", Kind: fixtab.Float},
	{Name: "upr_IPm2", Kind: fixtab.Float},
	{Name: "nbobs_com", Kind: fixtab.Int},
	{Name: "DEP", Kind: fixtab.String},
	{Name: "TYPPRED", Kind: fixtab.String},
}

// encodeTable writes one typology's observations as its artifact.
func encodeTable(w io.Writer, obs observations) error {
	rows := make(map[string][]fixtab.Value, len(obs))
	for code, o := range obs {
		l := o.labels.Value()
		rows[code] = []fixtab.Value{
			fixtab.F(o.median), fixtab.F(o.lower), fixtab.F(o.upper),
			fixtab.I(int64(o.count)), fixtab.S(l.department), fixtab.S(l.prediction),
		}
	}
	return fixtab.Encode(w, 5, "", tableColumns, rows)
}

// openTable opens one typology's artifact in place.
func openTable(data string) (table, error) {
	t, err := fixtab.Open(data)
	if err != nil {
		return table{}, err
	}
	tab := table{t: t}
	for i, dst := range []*int{&tab.med, &tab.lower, &tab.upper, &tab.count, &tab.dep, &tab.pt} {
		c, ok := t.Column(tableColumns[i].Name)
		if !ok {
			return table{}, fmt.Errorf("missing column %q", tableColumns[i].Name)
		}
		*dst = c
	}
	return tab, nil
}

var (
	indexOnce  sync.Once
	indexCache *Index
	indexErr   error
)

// Load returns the singleton lookup index, resolving each typology table
// from dir (the datadir) with a fallback to the embedded copies and
// opening them on first call. The dir from the first call wins for the
// process lifetime. A missing (non-embedded) typology contributes an empty
// table rather than failing the whole index.
//
// Errors are sticky: if the first call fails, every subsequent call returns
// the same error.
func Load(dir string) (*Index, error) {
	indexOnce.Do(func() {
		indexCache, indexErr = parseAll(dir)
	})
	return indexCache, indexErr
}

// Lookup returns the carte des loyers observation for the given INSEE
// code under the requested typology. The `ok` flag is false when the
// INSEE is not in the dataset (e.g. DOM-TOM, recently-merged commune).
func (idx *Index) Lookup(insee string, typ Typology) (Row, bool) {
	if idx == nil {
		return Row{}, false
	}
	insee = strings.TrimSpace(insee)
	tab, ok := idx.byTypology[typ]
	if insee == "" || !ok {
		return Row{}, false
	}
	r, ok := tab.t.Row(insee)
	if !ok {
		return Row{}, false
	}
	row := Row{InseeCode: insee}
	row.LoyerMedCC, _ = tab.t.Float(r, tab.med)
	row.LoyerLowerCC, _ = tab.t.Float(r, tab.lower)
	row.LoyerUpperCC, _ = tab.t.Float(r, tab.upper)
	n, _ := tab.t.Int(r, tab.count)
	row.NbObsCommune = int(n)
	row.Department, _ = tab.t.String(r, tab.dep)
	row.PredType, _ = tab.t.String(r, tab.pt)
	return row, true
}

// Count returns the number of observations parsed for the given
// typology. Useful for tests and operator-facing tools.
func (idx *Index) Count(typ Typology) int {
	if idx == nil {
		return 0
	}
	return idx.byTypology[typ].t.Len()
}

func parseAll(dir string) (*Index, error) {
	idx := &Index{byTypology: make(map[Typology]table, len(fileSets))}
	for _, f := range fileSets {
		data, err := f.set.ReadString(dir)
		if errors.Is(err, dataset.ErrUnavailable) {
			continue
		}
		if err == nil {
			idx.byTypology[f.typ], err = openTable(data)
		}
		if err != nil {
			return nil, fmt.Errorf("carteloyers: %s: %w", f.set.Processed.Name, err)
		}
	}
	return idx, nil
}

func parseCSV(src io.Reader) (observations, error) {
	r := csv.NewReader(src)
	r.Comma = ';'
	r.ReuseRecord = true
	// header
	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	col := map[string]int{}
	for i, name := range header {
		col[strings.TrimSpace(name)] = i
	}
	required := []string{"INSEE_C", "DEP", "loypredm2", "lwr_IPm2", "upr_IPm2", "TYPPRED", "nbobs_com"}
	for _, name := range required {
		if _, ok := col[name]; !ok {
			return nil, fmt.Errorf("missing column %q in header %v", name, header)
		}
	}
	out := make(observations, 35_000)
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read row: %w", err)
		}
		insee := strings.TrimSpace(rec[col["INSEE_C"]])
		if insee == "" {
			continue
		}
		med, ok1 := frnorm.ParseFRFloat(rec[col["loypredm2"]])
		lo, ok2 := frnorm.ParseFRFloat(rec[col["lwr_IPm2"]])
		hi, ok3 := frnorm.ParseFRFloat(rec[col["upr_IPm2"]])
		if !ok1 || !ok2 || !ok3 {
			// Skip malformed rows quietly — the dataset rarely
			// carries them but we don't want a single bad value
			// to abort startup.
			continue
		}
		nb, _ := strconv.Atoi(strings.TrimSpace(rec[col["nbobs_com"]]))
		// csv.Reader stores the fields of a record in one backing string.
		// Only the commune code and the shared labels outlive this iteration.
		out[strings.Clone(insee)] = observation{
			labels: unique.Make(labels{
				department: strings.TrimSpace(rec[col["DEP"]]),
				prediction: strings.TrimSpace(rec[col["TYPPRED"]]),
			}),
			median: med,
			lower:  lo,
			upper:  hi,
			count:  nb,
		}
	}
	return out, nil
}
