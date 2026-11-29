// Package fixtab encodes a table of rows keyed by a fixed-width code, such as
// a per-commune dataset keyed by INSEE code, in a layout that is read where it
// lies, without decoding it into Go values.
//
// A dataset embedded with go:embed into a string variable stays in the
// read-only data of the binary. Reading it in place costs no heap: the
// operating system pages in only the parts a lookup touches, and every
// process running the same binary shares those pages. Decoding the same
// dataset from JSON costs a map per row on the heap, which the garbage
// collector scans at every cycle.
//
//	var buf bytes.Buffer
//	_ = fixtab.Encode(&buf, 5, "", []fixtab.Column{{Name: "rate", Kind: fixtab.Float}},
//		map[string][]fixtab.Value{"75056": {fixtab.F(9.1)}})
//	t, _ := fixtab.Open(buf.String())
//	r, _ := t.Row("75056")
//	rate, ok := t.Float(r, 0) // 9.1, true
//
// Every cell can be absent, which differs from a zero value. Floats are
// stored as their IEEE-754 bits, so a value reads back exactly.
//
// # Layout
//
// All integers are little endian. The header is the magic "FXT1", the key
// width (uint16), the row count (uint32), the column count (uint16), the
// metadata length (uint32) and the metadata, then per column a name length
// (uint8), the name and a Kind (uint8). The sorted
// keys follow, then per column a presence bitmap of ceil(rows/8) bytes and
// the cells: 8 bytes for Int and Float, and for String a uint32 offset and
// a uint16 length into the string pool that ends the table.
package fixtab

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"unsafe"
)

// Kind is the type of a column's cells.
type Kind uint8

// The kinds of column.
const (
	Int Kind = iota + 1
	Float
	// String holds strings of up to 65 535 bytes.
	String
	// Blob holds byte strings of up to 4 GiB, such as an encoded geometry.
	Blob
)

func (k Kind) width() int {
	switch k {
	case Int, Float:
		return 8
	case String:
		return 6
	case Blob:
		return 8
	}
	return 0
}

// Column describes one column of a table.
type Column struct {
	Name string
	Kind Kind
}

// Value is one cell handed to Encode. The zero Value is an absent cell.
type Value struct {
	i  int64
	f  float64
	s  string
	ok bool
}

// I returns a present Int cell.
func I(v int64) Value { return Value{i: v, ok: true} }

// F returns a present Float cell.
func F(v float64) Value { return Value{f: v, ok: true} }

// S returns a present String cell.
func S(v string) Value { return Value{s: v, ok: true} }

const magic = "FXT1"

// Encode writes rows as a table. Every key must be at most keyWidth bytes long;
// a shorter one is padded with NUL bytes, which a key may not contain, and
// every row must hold one Value per column, in column order. meta is stored
// as is, for the dataset's own description (Table.Meta).
func Encode(w io.Writer, keyWidth int, meta string, cols []Column, rows map[string][]Value) error {
	if keyWidth <= 0 || keyWidth > math.MaxUint16 || len(cols) > math.MaxUint16 || len(rows) > math.MaxUint32 || len(meta) > math.MaxUint32 {
		return errors.New("fixtab: table too large")
	}
	keys := make([]string, 0, len(rows))
	padded := func(k string) string { return k + strings.Repeat("\x00", keyWidth-len(k)) }
	for k, vs := range rows {
		if k == "" || len(k) > keyWidth || strings.IndexByte(k, 0) >= 0 {
			return fmt.Errorf("fixtab: key %q is empty, longer than %d bytes or holds a NUL", k, keyWidth)
		}
		if len(vs) != len(cols) {
			return fmt.Errorf("fixtab: row %q has %d cells, want %d", k, len(vs), len(cols))
		}
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(padded(a), padded(b)) })

	var b bytes.Buffer
	b.WriteString(magic)
	b.Write(binary.LittleEndian.AppendUint16(nil, uint16(keyWidth)))
	b.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(keys))))
	b.Write(binary.LittleEndian.AppendUint16(nil, uint16(len(cols))))
	b.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(meta))))
	b.WriteString(meta)
	for _, c := range cols {
		if len(c.Name) > math.MaxUint8 || c.Kind.width() == 0 {
			return fmt.Errorf("fixtab: bad column %q", c.Name)
		}
		b.WriteByte(byte(len(c.Name)))
		b.WriteString(c.Name)
		b.WriteByte(byte(c.Kind))
	}
	for _, k := range keys {
		b.WriteString(padded(k))
	}
	var pool strings.Builder
	offsets := map[string]uint32{}
	for ci, c := range cols {
		bits := make([]byte, (len(keys)+7)/8)
		for r, k := range keys {
			if rows[k][ci].ok {
				bits[r/8] |= 1 << (r % 8)
			}
		}
		b.Write(bits)
		for _, k := range keys {
			v := rows[k][ci]
			switch c.Kind {
			case Int:
				b.Write(binary.LittleEndian.AppendUint64(nil, uint64(v.i)))
			case Float:
				b.Write(binary.LittleEndian.AppendUint64(nil, math.Float64bits(v.f)))
			case String, Blob:
				if c.Kind == String && len(v.s) > math.MaxUint16 || len(v.s) > math.MaxUint32 {
					return fmt.Errorf("fixtab: %d bytes in column %q", len(v.s), c.Name)
				}
				off, seen := offsets[v.s]
				if !seen {
					if pool.Len()+len(v.s) > math.MaxUint32 {
						return errors.New("fixtab: string pool too large")
					}
					off = uint32(pool.Len())
					offsets[v.s] = off
					pool.WriteString(v.s)
				}
				b.Write(binary.LittleEndian.AppendUint32(nil, off))
				if c.Kind == String {
					b.Write(binary.LittleEndian.AppendUint16(nil, uint16(len(v.s))))
				} else {
					b.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(v.s))))
				}
			}
		}
	}
	b.WriteString(pool.String())
	_, err := w.Write(b.Bytes())
	return err
}

// Table reads an encoded table in place. Its methods are safe for concurrent
// use, and none of them allocates.
type Table struct {
	data  string
	meta  string
	keyW  int
	rows  int
	keys  string
	cols  []column
	names map[string]int
	list  []string
	pool  string
}

type column struct {
	kind  Kind
	bits  string
	cells string
}

// Open checks the layout of data and returns a Table that reads it in place.
// data must stay unchanged for the life of the Table.
func Open(data string) (*Table, error) {
	t := &Table{data: data, names: map[string]int{}}
	p := 0
	take := func(n int) (string, error) {
		if n < 0 || len(data)-p < n {
			return "", errors.New("fixtab: truncated table")
		}
		s := data[p : p+n]
		p += n
		return s, nil
	}
	head, err := take(len(magic) + 12)
	if err != nil {
		return nil, err
	}
	if head[:len(magic)] != magic {
		return nil, errors.New("fixtab: not a table")
	}
	h := bytesOf(head[len(magic):])
	t.keyW = int(binary.LittleEndian.Uint16(h[0:]))
	t.rows = int(binary.LittleEndian.Uint32(h[2:]))
	ncols := int(binary.LittleEndian.Uint16(h[6:]))
	if t.meta, err = take(int(binary.LittleEndian.Uint32(h[8:]))); err != nil {
		return nil, err
	}
	for range ncols {
		n, err := take(1)
		if err != nil {
			return nil, err
		}
		name, err := take(int(n[0]))
		if err != nil {
			return nil, err
		}
		k, err := take(1)
		if err != nil {
			return nil, err
		}
		kind := Kind(k[0])
		if kind.width() == 0 {
			return nil, fmt.Errorf("fixtab: column %q has unknown kind %d", name, kind)
		}
		t.names[name] = len(t.cols)
		t.list = append(t.list, name)
		t.cols = append(t.cols, column{kind: kind})
	}
	if t.keys, err = take(t.rows * t.keyW); err != nil {
		return nil, err
	}
	for i := range t.cols {
		if t.cols[i].bits, err = take((t.rows + 7) / 8); err != nil {
			return nil, err
		}
		if t.cols[i].cells, err = take(t.rows * t.cols[i].kind.width()); err != nil {
			return nil, err
		}
	}
	t.pool = data[p:]
	for i, c := range t.cols {
		if c.kind != String && c.kind != Blob {
			continue
		}
		for r := range t.rows {
			if off, n := t.span(i, r); off+n > len(t.pool) {
				return nil, fmt.Errorf("fixtab: string cell %d of column %d out of the pool", r, i)
			}
		}
	}
	return t, nil
}

// bytesOf views s as bytes without copying. The bytes must never be written.
func bytesOf(s string) []byte {
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// Meta returns the metadata the table was encoded with.
func (t *Table) Meta() string {
	if t == nil {
		return ""
	}
	return t.meta
}

// Len returns the number of rows.
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	return t.rows
}

// Column returns the index of the named column.
func (t *Table) Column(name string) (int, bool) {
	if t == nil {
		return 0, false
	}
	i, ok := t.names[name]
	return i, ok
}

// Columns returns the number of columns.
func (t *Table) Columns() int {
	if t == nil {
		return 0
	}
	return len(t.cols)
}

// ColumnName returns the name of column c.
func (t *Table) ColumnName(c int) string { return t.list[c] }

// Key returns the key of row r, without its padding.
func (t *Table) Key(r int) string {
	t.check(r)
	return strings.TrimRight(t.keys[r*t.keyW:(r+1)*t.keyW], "\x00")
}

// Row returns the row number of key, between 0 and Len()-1.
func (t *Table) Row(key string) (int, bool) {
	if t == nil || key == "" || len(key) > t.keyW {
		return 0, false
	}
	lo, hi := 0, t.rows
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if compareKey(t.keys[m*t.keyW:(m+1)*t.keyW], key) < 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < t.rows && compareKey(t.keys[lo*t.keyW:(lo+1)*t.keyW], key) == 0 {
		return lo, true
	}
	return 0, false
}

// Prefix returns the rows [lo, hi) whose key starts with prefix, in key order.
func (t *Table) Prefix(prefix string) (lo, hi int) {
	if t == nil || len(prefix) > t.keyW {
		return 0, 0
	}
	head := func(i int) string { return t.keys[i*t.keyW : i*t.keyW+len(prefix)] }
	lo = sort.Search(t.rows, func(i int) bool { return head(i) >= prefix })
	hi = lo + sort.Search(t.rows-lo, func(i int) bool { return head(lo+i) != prefix })
	return lo, hi
}

// compareKey compares a stored key with key padded by NUL bytes to the same
// width, without building the padded key.
func compareKey(stored, key string) int {
	if c := strings.Compare(stored[:len(key)], key); c != 0 {
		return c
	}
	for i := len(key); i < len(stored); i++ {
		if stored[i] != 0 {
			return 1
		}
	}
	return 0
}

// Has reports whether cell (r, col) holds a value.
func (t *Table) Has(r, col int) bool {
	t.check(r)
	return t.cols[col].bits[r/8]&(1<<(r%8)) != 0
}

// Int returns the Int cell (r, col).
func (t *Table) Int(r, col int) (int64, bool) {
	if !t.Has(r, col) {
		return 0, false
	}
	return int64(binary.LittleEndian.Uint64(bytesOf(t.cols[col].cells[r*8:]))), true
}

// Float returns the Float cell (r, col).
func (t *Table) Float(r, col int) (float64, bool) {
	if !t.Has(r, col) {
		return 0, false
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(bytesOf(t.cols[col].cells[r*8:]))), true
}

// String returns the String or Blob cell (r, col). The string shares the
// table's memory.
func (t *Table) String(r, col int) (string, bool) {
	if !t.Has(r, col) {
		return "", false
	}
	off, n := t.span(col, r)
	return t.pool[off : off+n], true
}

func (t *Table) span(col, r int) (off, n int) {
	if t.cols[col].kind == Blob {
		b := bytesOf(t.cols[col].cells[r*8 : r*8+8])
		return int(binary.LittleEndian.Uint32(b)), int(binary.LittleEndian.Uint32(b[4:]))
	}
	b := bytesOf(t.cols[col].cells[r*6 : r*6+6])
	return int(binary.LittleEndian.Uint32(b)), int(binary.LittleEndian.Uint16(b[4:]))
}

func (t *Table) check(r int) {
	if r < 0 || r >= t.Len() {
		panic(fmt.Sprintf("fixtab: row %d out of range [0, %d)", r, t.Len()))
	}
}
