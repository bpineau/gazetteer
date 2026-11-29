// Package columnar stores many small maps that draw their keys from one
// shared set, such as per-commune indicator maps decoded from a dataset, as a
// single read-only table.
//
// Decoding JSON into a map per row allocates a hash table and a fresh copy of
// every key for each row. For 35,000 communes with a dozen indicators each,
// that costs several times the memory of the values themselves. A Table keeps
// one copy of each key and one slice of cells, and rebuilds a row's map only
// when it is asked for.
//
//	t := columnar.New(map[string]map[string]float64{
//		"75056": {"burglary": 9.1, "fraud": 6.4},
//		"01001": {"burglary": 7.9},
//	})
//	row, ok := t.Lookup("01001") // map[burglary:7.9], true
//
// A Table distinguishes an absent key from a zero value, so Lookup returns
// exactly the map New was given for that row.
package columnar

import (
	"cmp"
	"slices"
)

// Table is a read-only set of maps keyed by a row code. Its methods are safe
// for concurrent use.
type Table[K cmp.Ordered, V any] struct {
	keys  []K
	rows  map[string]int32
	cells []V
	// set has one bit per cell: a cell whose bit is clear holds no value.
	set []uint64
}

// New builds a Table holding a copy of rows. Row numbers follow the sorted
// order of the row codes, so a caller can keep per-row data alongside the
// Table in a slice indexed by Row.
func New[K cmp.Ordered, V any](rows map[string]map[K]V) *Table[K, V] {
	cols := map[K]int{}
	for _, m := range rows {
		for k := range m {
			cols[k] = 0
		}
	}
	t := &Table[K, V]{keys: make([]K, 0, len(cols)), rows: make(map[string]int32, len(rows))}
	for k := range cols {
		t.keys = append(t.keys, k)
	}
	slices.Sort(t.keys)
	for i, k := range t.keys {
		cols[k] = i
	}
	codes := make([]string, 0, len(rows))
	for code := range rows {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	n := len(t.keys)
	t.cells = make([]V, len(codes)*n)
	t.set = make([]uint64, (len(t.cells)+63)/64)
	for r, code := range codes {
		t.rows[code] = int32(r)
		for k, v := range rows[code] {
			c := r*n + cols[k]
			t.cells[c] = v
			t.set[c/64] |= 1 << (c % 64)
		}
	}
	return t
}

// Len returns the number of rows.
func (t *Table[K, V]) Len() int {
	if t == nil {
		return 0
	}
	return len(t.rows)
}

// Row returns the row number of code, between 0 and Len()-1.
func (t *Table[K, V]) Row(code string) (int, bool) {
	if t == nil {
		return 0, false
	}
	r, ok := t.rows[code]
	return int(r), ok
}

// At returns a new map holding the values of row r. It panics when r is out
// of range.
func (t *Table[K, V]) At(r int) map[K]V {
	n := len(t.keys)
	out := make(map[K]V, n)
	for i, k := range t.keys {
		if c := r*n + i; t.set[c/64]&(1<<(c%64)) != 0 {
			out[k] = t.cells[c]
		}
	}
	return out
}

// Lookup returns a new map holding the values stored for code. The caller
// owns the map. ok is false when code is not a row.
func (t *Table[K, V]) Lookup(code string) (map[K]V, bool) {
	r, ok := t.Row(code)
	if !ok {
		return nil, false
	}
	return t.At(r), true
}
