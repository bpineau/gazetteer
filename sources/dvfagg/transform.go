package dvfagg

import (
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/stats"
	"github.com/bpineau/gazetteer/sources/dvf"
)

// Plausibility bounds on a single kept sale, from the validated
// screening methodology. A row outside them is dropped, never clamped,
// so a published median can sit ON a bound but never past it.
//
// They are TIGHTER than the sibling bounds in sources/dvf
// (SurfaceMaxM2 1 000, PricePerM2Min 100, PricePerM2Max 50 000), and
// deliberately: this cohort is APARTMENTS only, where dvf's is every
// built local. 250 m² is a very large flat and 1 000 m² is a manor; an
// apartment at 100 EUR/m² is a mislabelled garage or a family transfer,
// where a rural house on its land at that price is ordinary.
//
// What the bounds do to the shipped aggregate, measured on it: no
// commune median or p75 reaches maxPPM (the highest median is 17 000
// and the highest p75 16 865, both Paris), so the cap only trims the
// far tail of the deepest markets. Four of the 9 090 communes have a
// median of exactly minPPM, each on a single sale - the floor is at the
// edge of the real distribution down there, not above it. How many
// sub-floor rows were dropped cannot be read back from an aggregate;
// it needs the geo-dvf bulk files a refresh downloads.
const (
	minSurface = 9.0
	maxSurface = 250.0
	minPPM     = 300.0
	maxPPM     = 25000.0
	smallLo    = 18.0 // T1–T2 band
	smallHi    = 55.0
)

// acc accumulates the €/m² of every kept sale for one commune.
type acc struct {
	dept  string
	all   []float64
	small []float64
}

// accumulate reads one (already-decompressed) geo-dvf CSV and appends the
// €/m² of every single-lot apartment Vente into m, keyed by INSEE. A
// mutation is kept only when it holds exactly one Appartement and no other
// built local (Maison / commercial) — this drops multi-lot sales whose
// valeur_fonciere covers several lots. Locals are counted DISTINCT: geo-dvf
// repeats a local once per nature de culture of its parcel, and an apartment
// published on two such rows is still one apartment.
func accumulate(src io.Reader, m map[string]*acc) error {
	r := csv.NewReader(src)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return fmt.Errorf("dvfagg: header: %w", err)
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.TrimSpace(h)] = i
	}
	need := []string{"id_mutation", "nature_mutation", "type_local", "valeur_fonciere", "surface_reelle_bati", "code_commune", "code_departement"}
	for _, n := range need {
		if _, ok := col[n]; !ok {
			return fmt.Errorf("dvfagg: missing column %q", n)
		}
	}
	// optional reads a column the single-lot rule uses to tell locals apart
	// but can live without (an older export): "" when the file lacks it.
	optional := func(rec []string, name string) string {
		if i, ok := col[name]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}
	// Group rows by mutation so we can apply the single-lot filter. key
	// identifies the local a row describes: geo-dvf repeats a local once per
	// nature de culture of its parcel, and those rows are one local (the
	// rule dvf.FilterMutations applies). A row with no parcel id is its own.
	type row struct{ tl, insee, dept, vf, surf, key string }
	muts := map[string][]row{}
	n := 0
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("dvfagg: row: %w", err)
		}
		if rec[col["nature_mutation"]] != "Vente" {
			continue
		}
		tl := rec[col["type_local"]]
		if !dvf.IsBuiltLocal(tl) {
			continue // ignore Dépendance / Terrain etc.
		}
		id := rec[col["id_mutation"]]
		surf := rec[col["surface_reelle_bati"]]
		n++
		key := fmt.Sprintf("row#%d", n)
		if parcelle := optional(rec, "id_parcelle"); parcelle != "" {
			key = strings.Join([]string{parcelle, tl, surf, optional(rec, "nombre_pieces_principales"), optional(rec, "lot1_numero")}, "|")
		}
		muts[id] = append(muts[id], row{
			tl: tl, insee: rec[col["code_commune"]], dept: rec[col["code_departement"]],
			vf: rec[col["valeur_fonciere"]], surf: surf, key: key,
		})
	}
	for _, rows := range muts {
		apts := 0
		var a row
		bad := false
		seen := map[string]bool{}
		for _, x := range rows {
			if seen[x.key] {
				continue // the same local on another culture row
			}
			seen[x.key] = true
			switch {
			case x.tl == "Appartement":
				apts++
				a = x
			case dvf.IsBuiltLocal(x.tl):
				bad = true
			}
		}
		if apts != 1 || bad {
			continue
		}
		vf, e1 := strconv.ParseFloat(a.vf, 64)
		surf, e2 := strconv.ParseFloat(a.surf, 64)
		if e1 != nil || e2 != nil || surf < minSurface || surf > maxSurface || vf <= 0 {
			continue
		}
		ppm := vf / surf
		if ppm < minPPM || ppm > maxPPM {
			continue
		}
		ins := strings.TrimSpace(a.insee)
		if ins == "" {
			continue
		}
		e := m[ins]
		if e == nil {
			e = &acc{dept: strings.TrimSpace(a.dept)}
			m[ins] = e
		}
		e.all = append(e.all, ppm)
		if surf >= smallLo && surf <= smallHi {
			e.small = append(e.small, ppm)
		}
	}
	return nil
}

// finalize turns the accumulators into per-commune Results (percentiles,
// numpy-linear on the sorted €/m² samples, rounded to 2 dp).
func finalize(m map[string]*acc) map[string]Result {
	out := make(map[string]Result, len(m))
	for ins, e := range m {
		sort.Float64s(e.all)
		sort.Float64s(e.small)
		r := Result{
			Dept:             e.dept,
			N:                len(e.all),
			NSmall:           len(e.small),
			PriceP25EURM2:    stats.Round(stats.Percentile(e.all, 0.25), 2),
			PriceMedianEURM2: stats.Round(stats.Percentile(e.all, 0.50), 2),
			PriceP75EURM2:    stats.Round(stats.Percentile(e.all, 0.75), 2),
		}
		if len(e.small) > 0 {
			r.PriceMedianSmallEURM2 = stats.Round(stats.Percentile(e.small, 0.50), 2)
		}
		out[ins] = r
	}
	return out
}

// Vintage: the 3 most recent full DVF years, used to build the next refresh's
// raw file set. geo-dvf 2025 is published, so the window is 2023-2025. (The
// embedded artifact is regenerated by `gazetteer refresh --go-embed-update
// dvfagg`, a multi-GB per-department download.) On a refresh, years and
// Vintage (loader.go) move together, with Vintage set to December of the last
// year in years.
var years = []string{"2023", "2024", "2025"}

// depts lists every geo-dvf department file code (métropole + Corse + DOM).
var depts = buildDepts()

// notInDVF are départements absent from DVF / geo-dvf, so declaring their
// URLs would 404 the refresh (the download phase is fatal on a missing raw
// file). Alsace-Moselle (57, 67, 68) keeps the Livre Foncier rather than the
// cadastre; Mayotte (976) is not published in geo-dvf.
var notInDVF = map[string]bool{"57": true, "67": true, "68": true, "976": true}

func buildDepts() []string {
	var d []string
	for i := 1; i <= 95; i++ {
		if i == 20 { // Corsica is 2A/2B in geo-dvf
			continue
		}
		if code := fmt.Sprintf("%02d", i); !notInDVF[code] {
			d = append(d, code)
		}
	}
	for _, code := range []string{"2A", "2B", "971", "972", "973", "974", "976"} {
		if !notInDVF[code] {
			d = append(d, code)
		}
	}
	return d
}

// rawName is the flat dataset-local name for a year × dept file.
// Must be a clean single path element (no slashes) to satisfy dataset.validName.
func rawName(year, dep string) string { return year + "_" + dep + ".csv.gz" }

func rawURL(year, dep string) string {
	return "https://files.data.gouv.fr/geo-dvf/latest/csv/" + year + "/departements/" + dep + ".csv.gz"
}

// rawFiles is the full dept×year input list declared on the dataset.Set.
func rawFiles() []dataset.File {
	out := make([]dataset.File, 0, len(years)*len(depts))
	for _, y := range years {
		for _, d := range depts {
			out = append(out, dataset.File{Name: rawName(y, d), URL: rawURL(y, d)})
		}
	}
	return out
}

// transform is the dataset.Transform: gunzip every raw file, aggregate, write CSV.
func transform(ctx context.Context, raw dataset.RawSet, dst io.Writer) error {
	files := rawFiles()
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return transformFiles(ctx, raw, names, dst)
}

// transformFiles is the testable inner loop (decoupled from rawFiles()).
func transformFiles(ctx context.Context, raw dataset.RawSet, names []string, dst io.Writer) error {
	m := map[string]*acc{}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		rc, err := raw.Open(name)
		if err != nil {
			// A missing dept/year file is non-fatal (some DOM gaps).
			continue
		}
		gzr, err := gzip.NewReader(rc)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("dvfagg: gunzip %s: %w", name, err)
		}
		err = accumulate(gzr, m)
		_ = gzr.Close()
		_ = rc.Close()
		if err != nil {
			return fmt.Errorf("dvfagg: %s: %w", name, err)
		}
	}
	rows := finalize(m)
	if len(rows) == 0 {
		return errors.New("dvfagg: transform produced no rows")
	}
	// deterministic order
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := csv.NewWriter(dst)
	w.Comma = ';'
	if err := w.Write([]string{"INSEE_C", "DEP", "n", "p25", "p50", "p75", "n_small", "p50_small"}); err != nil {
		return err
	}
	for _, k := range keys {
		r := rows[k]
		if err := w.Write([]string{
			k, r.Dept, strconv.Itoa(r.N),
			f2(r.PriceP25EURM2), f2(r.PriceMedianEURM2), f2(r.PriceP75EURM2),
			strconv.Itoa(r.NSmall), f2(r.PriceMedianSmallEURM2),
		}); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// f2 prints a float with no trailing zeros (point decimals), e.g. 2500 not 2500.00.
func f2(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// validate gates publication: the rebuilt CSV must parse and be non-empty.
func validate(r io.Reader) error {
	idx, err := parseCSV(r)
	if err != nil {
		return err
	}
	if len(idx.byINSEE) == 0 {
		return errors.New("dvfagg: validated artifact has no rows")
	}
	return nil
}
