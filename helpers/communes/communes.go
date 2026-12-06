// Package communes exposes a lookup table over the ~35 000 French
// communes (including the Paris/Lyon/Marseille arrondissements).
//
// Source: https://geo.api.gouv.fr/communes (snapshot embedded as
// data/france.csv at build time). Format: insee,dept,lon,lat,name.
//
// The table supports INSEE -> Commune lookup, neighbor search by
// haversine radius, same-department enumeration and reverse city-name
// -> department lookup.
package communes

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/geodist"
)

// Commune is the in-memory record for one row of france.csv.
type Commune struct {
	INSEE string
	Dept  string
	Lon   float64
	Lat   float64
	Name  string
}

// Communes is the contract every consumer talks to. Concrete impl:
// the file-backed Table built by NewTable / NewEmbedded.
type Communes interface {
	// Lookup returns the Commune for an INSEE code, or (zero, false).
	Lookup(insee string) (Commune, bool)

	// Neighbors returns the INSEE codes of communes whose centroid is
	// within radiusKm of the centroid of `insee`. Always includes
	// `insee` itself when it is known.
	Neighbors(insee string, radiusKm float64) []string

	// SameDepartment returns the INSEE codes of every commune sharing
	// the same department code as `insee`.
	SameDepartment(insee string) []string
}

// Table is an in-memory Communes implementation. Default() opens the
// prebuilt embedded fixtab table in place (zero heap decode); NewTable builds
// a small slice-backed instance for tests and custom datasets.
type Table struct {
	// fxt backs tables opened from the prebuilt france.fxt file (read in
	// place from the binary's read-only data). Nil when built via NewTable.
	fxt     *fixtab.Table
	colDept int
	colLon  int
	colLat  int
	colName int

	rows []Commune
	// byID and byDpt hold row numbers sorted by INSEE, and by (departement,
	// INSEE), for slice-backed tables built by NewTable. byID keeps the last
	// row of a repeated INSEE code.
	byID  []int32
	byDpt []int32

	// namesOnce guards the lazy construction of names, the index of the
	// reverse lookups by name (CityDepts, INSEEByCityDept, CityZip,
	// ResolveINSEE). Most callers never reach for it.
	namesOnce sync.Once
	names     nameIndex
}

func (t *Table) len() int {
	if t.fxt != nil {
		return t.fxt.Len()
	}
	return len(t.rows)
}

func (t *Table) rowAt(i int) Commune {
	if t.fxt != nil {
		dept, _ := t.fxt.String(i, t.colDept)
		lon, _ := t.fxt.Float(i, t.colLon)
		lat, _ := t.fxt.Float(i, t.colLat)
		name, _ := t.fxt.String(i, t.colName)
		return Commune{
			INSEE: t.fxt.Key(i),
			Dept:  dept,
			Lon:   lon,
			Lat:   lat,
			Name:  name,
		}
	}
	return t.rows[i]
}

// NewTable builds a Table from a slice. The slice is copied; callers may
// mutate their original after the call. Departments are pre-indexed.
func NewTable(rows []Commune) *Table {
	t := &Table{
		rows: make([]Commune, len(rows)),
	}
	copy(t.rows, rows)
	all := make([]int32, len(rows))
	for i := range all {
		all[i] = int32(i)
	}
	byID := slices.Clone(all)
	slices.SortStableFunc(byID, func(a, b int32) int { return strings.Compare(t.rows[a].INSEE, t.rows[b].INSEE) })
	for _, r := range byID {
		if n := len(t.byID); n > 0 && t.rows[t.byID[n-1]].INSEE == t.rows[r].INSEE {
			t.byID[n-1] = r // the last row wins
			continue
		}
		t.byID = append(t.byID, r)
	}
	t.byID = slices.Clip(t.byID)
	t.byDpt = all
	slices.SortStableFunc(t.byDpt, func(a, b int32) int {
		ra, rb := &t.rows[a], &t.rows[b]
		return cmp.Or(strings.Compare(ra.Dept, rb.Dept), strings.Compare(ra.INSEE, rb.INSEE))
	})
	return t
}

// Lookup implements Communes.Lookup.
func (t *Table) Lookup(insee string) (Commune, bool) {
	if t == nil {
		return Commune{}, false
	}
	if t.fxt != nil {
		r, ok := t.fxt.Row(insee)
		if !ok {
			return Commune{}, false
		}
		return t.rowAt(r), true
	}
	i, ok := slices.BinarySearchFunc(t.byID, insee, func(r int32, k string) int { return strings.Compare(t.rows[r].INSEE, k) })
	if !ok {
		return Commune{}, false
	}
	return t.rows[t.byID[i]], true
}

// kmPerDegreeLat is one degree of latitude in kilometres on the sphere
// geodist measures on. Used for the bounding-box prefilter in Neighbors;
// a degree of longitude is this times cos(lat).
const kmPerDegreeLat = 111.195

// Neighbors implements Communes.Neighbors: EVERY commune whose centroid
// is within radiusKm, whatever département it belongs to.
//
// It scans the whole table, behind a bounding-box prefilter that costs
// two comparisons per row and leaves the haversine to the handful of
// candidates. The obvious optimisation - scan the same département
// first, widen only for a large radius - was there and was wrong at
// exactly the addresses that need it: a commune on a département
// boundary has half its neighbours on the other side. Neighbors("95063",
// 5.0) returned 2 communes where 10 lie within 5 km of Bezons, and
// Paray-Vieille-Poste (91479) 7 where 14 do. The DVF "neighborhood"
// tier runs at 5 km and read a market half the size it documents.
func (t *Table) Neighbors(insee string, radiusKm float64) []string {
	if t == nil {
		return nil
	}
	c, ok := t.Lookup(insee)
	if !ok {
		return nil
	}
	if radiusKm <= 0 {
		return []string{insee}
	}
	out := []string{insee}
	seen := map[string]struct{}{insee: {}}

	dLat := radiusKm / kmPerDegreeLat
	cosLat := math.Cos(c.Lat * math.Pi / 180)
	if cosLat < 0.01 { // near the poles a degree of longitude is nothing
		cosLat = 0.01
	}
	dLon := radiusKm / (kmPerDegreeLat * cosLat)

	if t.fxt != nil {
		for r := range t.fxt.Len() {
			oLat, _ := t.fxt.Float(r, t.colLat)
			if math.Abs(oLat-c.Lat) > dLat {
				continue
			}
			oLon, _ := t.fxt.Float(r, t.colLon)
			dl := math.Abs(oLon - c.Lon)
			if dl > 180 { // the short way round, for the Pacific collectivites
				dl = 360 - dl
			}
			if dl > dLon {
				continue
			}
			if HaversineKm(c.Lat, c.Lon, oLat, oLon) > radiusKm {
				continue
			}
			key := t.fxt.Key(r)
			if _, dup := seen[key]; !dup {
				out = append(out, key)
				seen[key] = struct{}{}
			}
		}
		sort.Strings(out)
		return out
	}

	for i := range t.rows {
		other := t.rows[i]
		if math.Abs(other.Lat-c.Lat) > dLat {
			continue
		}
		dl := math.Abs(other.Lon - c.Lon)
		if dl > 180 { // the short way round, for the Pacific collectivités
			dl = 360 - dl
		}
		if dl > dLon {
			continue
		}
		if HaversineKm(c.Lat, c.Lon, other.Lat, other.Lon) > radiusKm {
			continue
		}
		if _, dup := seen[other.INSEE]; !dup {
			out = append(out, other.INSEE)
			seen[other.INSEE] = struct{}{}
		}
	}
	sort.Strings(out)
	return out
}

// CityDepts returns the sorted, deduplicated list of department codes
// in which a commune with the given (free-form) name exists. Matching
// is on a normalized form (accent-folded, lowercased, alphanumerics
// only) so callers can pass user input directly. Returns nil for an
// unknown city or a nil receiver.
//
// Useful for guards that need to verify a city-name + postcode pair
// (e.g. reject a city upgraded to "75016" when the city only exists in
// dept 91).
//
// The arrondissement entries (Paris 1er .. 20e, Lyon 1er .. 9e,
// Marseille 1er .. 16e) appear under their full name "paris1earrondissement"
// etc., not under the bare "paris" — callers that pass the bare
// arrondissement-city should expect a miss and skip the guard rather
// than reject.
func (t *Table) CityDepts(name string) []string {
	if t == nil {
		return nil
	}
	key := normalizeCityName(name)
	if key == "" {
		return nil
	}
	return t.deptsOf(key)
}

// normalizeCityName produces a stable lookup key for CityDepts. Folds
// accents to ASCII (best-effort: NFKD-light over the Latin-1 range),
// lowercases, and strips every non-alphanumeric rune. Mirrors the
// lighter-weight side of matching.CityNormalized (which lives in a
// downstream package and can't be imported from here without a cycle).
func normalizeCityName(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == 'à', r == 'â', r == 'ä':
			b.WriteRune('a')
		case r == 'é', r == 'è', r == 'ê', r == 'ë':
			b.WriteRune('e')
		case r == 'î', r == 'ï':
			b.WriteRune('i')
		case r == 'ô', r == 'ö':
			b.WriteRune('o')
		case r == 'ù', r == 'û', r == 'ü':
			b.WriteRune('u')
		case r == 'ÿ':
			b.WriteRune('y')
		case r == 'ç':
			b.WriteRune('c')
		case r == '\u0153': // oe ligature (lowercase; strings.ToLower folded OE)
			b.WriteString("oe")
		case r == '\u00e6': // ae ligature (lowercase; strings.ToLower folded AE)
			b.WriteString("ae")
		case unicode.IsLetter(r):
			// Any other letter we can't fold cheaply: drop it. Cheap
			// approximation — keeps the key shape for ASCII-heavy
			// inputs (which dominates a French commune corpus).
		}
	}
	return b.String()
}

// All returns a defensive copy of every Commune in the table. The caller
// may mutate the returned slice without affecting the Table's internal state.
func (t *Table) All() []Commune {
	if t == nil {
		return nil
	}
	if t.fxt != nil {
		n := t.fxt.Len()
		out := make([]Commune, n)
		for i := range n {
			out[i] = t.rowAt(i)
		}
		return out
	}
	out := make([]Commune, len(t.rows))
	copy(out, t.rows)
	return out
}

// SameDepartment implements Communes.SameDepartment.
func (t *Table) SameDepartment(insee string) []string {
	if t == nil {
		return nil
	}
	c, ok := t.Lookup(insee)
	if !ok {
		return nil
	}
	if t.fxt != nil {
		lo, hi := t.fxt.Prefix(c.Dept)
		out := make([]string, 0, hi-lo)
		for r := lo; r < hi; r++ {
			if dept, _ := t.fxt.String(r, t.colDept); dept == c.Dept {
				out = append(out, t.fxt.Key(r))
			}
		}
		return out
	}
	lo, _ := slices.BinarySearchFunc(t.byDpt, c.Dept, func(r int32, d string) int { return strings.Compare(t.rows[r].Dept, d) })
	var out []string
	for _, r := range t.byDpt[lo:] {
		if t.rows[r].Dept != c.Dept {
			break
		}
		out = append(out, t.rows[r].INSEE)
	}
	return out
}

// NearestDept returns the département code of the commune whose centroid
// is closest to `(lat, lon)`. Returns "" when the table is empty or the
// inputs are unset (lat == 0 && lon == 0 — the geocoder sentinel handled
// elsewhere). The scan is O(N) over ~35 000 rows (~5 ms on commodity
// hardware) — fine for the per-listing scrape hot path.
//
// Used by the source mappers (vench, licitor) to reject lat/lon emitted
// for a property when the point falls in a different département than
// the property's zip — a class of bug observed when source HTML
// embeds the wrong cadastre iframe / gmap pin.
func (t *Table) NearestDept(lat, lon float64) string {
	if t == nil || t.len() == 0 {
		return ""
	}
	if lat == 0 && lon == 0 {
		return ""
	}
	if t.fxt != nil {
		bestRow := -1
		bestDist := math.MaxFloat64
		for r := range t.fxt.Len() {
			rLat, _ := t.fxt.Float(r, t.colLat)
			rLon, _ := t.fxt.Float(r, t.colLon)
			if d := HaversineKm(lat, lon, rLat, rLon); d < bestDist {
				bestDist = d
				bestRow = r
			}
		}
		if bestRow < 0 {
			return ""
		}
		dept, _ := t.fxt.String(bestRow, t.colDept)
		return dept
	}
	var bestDept string
	bestDist := math.MaxFloat64
	for i := range t.rows {
		d := HaversineKm(lat, lon, t.rows[i].Lat, t.rows[i].Lon)
		if d < bestDist {
			bestDist = d
			bestDept = t.rows[i].Dept
		}
	}
	return bestDept
}

// HaversineKm returns the great-circle distance between two (lat, lon)
// points in kilometers. Historical re-export of [geodist.KmBetween]:
// `helpers/communes` was the only public package exposing this utility,
// so existing callers depend on it. New callers should import
// `helpers/geodist` directly to avoid pulling the embedded INSEE CSVs
// (~1.4 MB france.csv plus ~0.5 MB insee_cp.csv) along with them.
func HaversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	return geodist.KmBetween(lat1, lon1, lat2, lon2)
}
