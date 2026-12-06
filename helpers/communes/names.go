package communes

import (
	"cmp"
	"slices"
	"sort"
	"strings"
)

// nameIndex serves the reverse lookups by commune name (CityDepts,
// INSEEByCityDept, CityZip, ResolveINSEE). It orders the rows of the table by
// (normalized name, département, INSEE) and keeps one row number per entry
// plus the normalized names packed in one string: a few hundred kilobytes
// where maps of name to slices took about nine megabytes.
type nameIndex struct {
	names string   // normalized names, packed in entry order
	ends  []uint32 // ends[i] is the end of entry i's name in names
	rows  []int32  // entry i is row rows[i] of the table
}

// buildNameIndex indexes every row with a non-empty normalized name.
func (t *Table) buildNameIndex() {
	type entry struct {
		name string
		row  int32
	}
	n := t.len()
	entries := make([]entry, 0, n)
	for i := range n {
		c := t.rowAt(i)
		if k := normalizeCityName(c.Name); k != "" {
			entries = append(entries, entry{k, int32(i)})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int {
		ra, rb := t.rowAt(int(a.row)), t.rowAt(int(b.row))
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(ra.Dept, rb.Dept), strings.Compare(ra.INSEE, rb.INSEE))
	})
	var b strings.Builder
	idx := nameIndex{ends: make([]uint32, len(entries)), rows: make([]int32, len(entries))}
	for i, e := range entries {
		b.WriteString(e.name)
		idx.ends[i] = uint32(b.Len())
		idx.rows[i] = e.row
	}
	idx.names = b.String()
	t.names = idx
}

func (x *nameIndex) name(i int) string {
	start := uint32(0)
	if i > 0 {
		start = x.ends[i-1]
	}
	return x.names[start:x.ends[i]]
}

// span returns the entries [lo, hi) whose normalized name is key.
func (x *nameIndex) span(key string) (lo, hi int) {
	n := len(x.rows)
	lo = sort.Search(n, func(i int) bool { return x.name(i) >= key })
	hi = lo + sort.Search(n-lo, func(i int) bool { return x.name(lo+i) != key })
	return lo, hi
}

// nameIndex builds the index on first use.
func (t *Table) nameIndex() *nameIndex {
	t.namesOnce.Do(t.buildNameIndex)
	return &t.names
}

// deptsOf returns the sorted, deduplicated départements of the communes
// whose normalized name is key, nil when there is none.
func (t *Table) deptsOf(key string) []string {
	x := t.nameIndex()
	lo, hi := x.span(key)
	var out []string
	for i := lo; i < hi; i++ {
		d := t.rowAt(int(x.rows[i])).Dept
		if len(out) == 0 || out[len(out)-1] != d {
			out = append(out, d)
		}
	}
	return out
}

// inseesOf returns the sorted, deduplicated INSEE codes of the communes whose
// normalized name is key in département dept, nil when there is none or
// dept is empty.
func (t *Table) inseesOf(key, dept string) []string {
	if dept == "" {
		return nil
	}
	x := t.nameIndex()
	lo, hi := x.span(key)
	var out []string
	for i := lo; i < hi; i++ {
		c := t.rowAt(int(x.rows[i]))
		if c.Dept == dept && (len(out) == 0 || out[len(out)-1] != c.INSEE) {
			out = append(out, c.INSEE)
		}
	}
	return out
}
