package fixtab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"reflect"
	"unsafe"
)

// Rows is a Table whose columns are the fields of a flat struct type T, one
// column per exported field, named after it. Fields may be of any integer
// kind, float64, string or bool, or of a named type over one of those; a
// string field tagged `fixtab:"blob"` is stored as a Blob, for values over
// 64 KiB. A lookup fills a T from its row without allocating; its strings share the
// table's memory.
//
//	type Entry struct {
//		Label string
//		Rate  float64
//	}
//	var buf bytes.Buffer
//	_ = fixtab.EncodeRows(&buf, 5, "", map[string]Entry{"75056": {"Paris", 1.5}})
//	rows, _ := fixtab.OpenRows[Entry](buf.String())
//	e, ok := rows.Lookup("75056") // {Paris 1.5}, true
type Rows[T any] struct {
	t      *Table
	fields []field
}

type field struct {
	name string
	kind reflect.Kind
	off  uintptr
	col  int
	blob bool // a string field tagged `fixtab:"blob"`, stored as a Blob
}

// fieldsOf lists the columns of T, or fails when T is not a flat struct.
func fieldsOf[T any]() ([]field, error) {
	typ := reflect.TypeFor[T]()
	if typ.Kind() != reflect.Struct {
		return nil, fmt.Errorf("fixtab: %s is not a struct", typ)
	}
	var fs []field
	for _, sf := range reflect.VisibleFields(typ) {
		if !sf.IsExported() || len(sf.Index) != 1 {
			continue
		}
		k := sf.Type.Kind()
		switch k {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint8, reflect.Uint16, reflect.Uint32,
			reflect.Float64, reflect.String, reflect.Bool:
		default:
			return nil, fmt.Errorf("fixtab: field %s.%s of kind %s is not supported", typ, sf.Name, k)
		}
		fs = append(fs, field{name: sf.Name, kind: k, off: sf.Offset, blob: sf.Tag.Get("fixtab") == "blob"})
	}
	return fs, nil
}

func (f field) column() Column {
	switch f.kind {
	case reflect.Float64:
		return Column{Name: f.name, Kind: Float}
	case reflect.String:
		if f.blob {
			return Column{Name: f.name, Kind: Blob}
		}
		return Column{Name: f.name, Kind: String}
	default:
		return Column{Name: f.name, Kind: Int}
	}
}

// EncodeRows writes rows as a table with one column per field of T.
func EncodeRows[T any](w io.Writer, keyWidth int, meta string, rows map[string]T) error {
	fs, err := fieldsOf[T]()
	if err != nil {
		return err
	}
	cols := make([]Column, len(fs))
	for i, f := range fs {
		cols[i] = f.column()
	}
	cells := make(map[string][]Value, len(rows))
	for key, v := range rows {
		p := unsafe.Pointer(&v)
		row := make([]Value, len(fs))
		for i, f := range fs {
			row[i] = f.get(unsafe.Add(p, f.off))
		}
		cells[key] = row
	}
	return Encode(w, keyWidth, meta, cols, cells)
}

// OpenRows opens data, a table written by EncodeRows for the same T, in
// place. A field of T without a column of the matching kind is an error.
func OpenRows[T any](data string) (*Rows[T], error) {
	fs, err := fieldsOf[T]()
	if err != nil {
		return nil, err
	}
	t, err := Open(data)
	if err != nil {
		return nil, err
	}
	for i, f := range fs {
		c, ok := t.Column(f.name)
		if !ok || t.cols[c].kind != f.column().Kind {
			return nil, fmt.Errorf("fixtab: no %v column %q for %s", f.column().Kind, f.name, reflect.TypeFor[T]())
		}
		fs[i].col = c
	}
	return &Rows[T]{t: t, fields: fs}, nil
}

// NewRows encodes rows and opens the result, for an Index built from Go
// values (a test stub, a JSON document) rather than read in place.
func NewRows[T any](keyWidth int, meta string, rows map[string]T) (*Rows[T], error) {
	var buf bytes.Buffer
	if err := EncodeRows(&buf, keyWidth, meta, rows); err != nil {
		return nil, err
	}
	return OpenRows[T](buf.String())
}

// Len returns the number of rows.
func (r *Rows[T]) Len() int {
	if r == nil {
		return 0
	}
	return r.t.Len()
}

// Meta returns the metadata the table was encoded with.
func (r *Rows[T]) Meta() string {
	if r == nil {
		return ""
	}
	return r.t.Meta()
}

// Key returns the key of row i.
func (r *Rows[T]) Key(i int) string { return r.t.Key(i) }

// At returns row i.
func (r *Rows[T]) At(i int) T {
	var v T
	p := unsafe.Pointer(&v)
	for _, f := range r.fields {
		f.set(r.t, i, unsafe.Add(p, f.off))
	}
	return v
}

// Lookup returns the row of key.
func (r *Rows[T]) Lookup(key string) (T, bool) {
	if r == nil {
		var zero T
		return zero, false
	}
	i, ok := r.t.Row(key)
	if !ok {
		var zero T
		return zero, false
	}
	return r.At(i), true
}

// All yields every row with its key, in key order.
func (r *Rows[T]) All() iter.Seq2[string, T] {
	return func(yield func(string, T) bool) {
		for i := range r.Len() {
			if !yield(r.Key(i), r.At(i)) {
				return
			}
		}
	}
}

// get reads the field at p as a cell.
func (f field) get(p unsafe.Pointer) Value {
	switch f.kind {
	case reflect.Int:
		return I(int64(*(*int)(p)))
	case reflect.Int8:
		return I(int64(*(*int8)(p)))
	case reflect.Int16:
		return I(int64(*(*int16)(p)))
	case reflect.Int32:
		return I(int64(*(*int32)(p)))
	case reflect.Int64:
		return I(*(*int64)(p))
	case reflect.Uint8:
		return I(int64(*(*uint8)(p)))
	case reflect.Uint16:
		return I(int64(*(*uint16)(p)))
	case reflect.Uint32:
		return I(int64(*(*uint32)(p)))
	case reflect.Bool:
		if *(*bool)(p) {
			return I(1)
		}
		return I(0)
	case reflect.Float64:
		return F(*(*float64)(p))
	default: // reflect.String
		return S(*(*string)(p))
	}
}

// set writes cell (row, f.col) of t into the field at p.
func (f field) set(t *Table, row int, p unsafe.Pointer) {
	switch f.kind {
	case reflect.Float64:
		*(*float64)(p), _ = t.Float(row, f.col)
		return
	case reflect.String:
		*(*string)(p), _ = t.String(row, f.col)
		return
	}
	n, _ := t.Int(row, f.col)
	switch f.kind {
	case reflect.Int:
		*(*int)(p) = int(n)
	case reflect.Int8:
		*(*int8)(p) = int8(n)
	case reflect.Int16:
		*(*int16)(p) = int16(n)
	case reflect.Int32:
		*(*int32)(p) = int32(n)
	case reflect.Int64:
		*(*int64)(p) = n
	case reflect.Uint8:
		*(*uint8)(p) = uint8(n)
	case reflect.Uint16:
		*(*uint16)(p) = uint16(n)
	case reflect.Uint32:
		*(*uint32)(p) = uint32(n)
	case reflect.Bool:
		*(*bool)(p) = n != 0
	}
}

// EncodeIndex is EncodeRows with meta stored as JSON, the usual shape of a
// dataset: a description, then one row per code.
func EncodeIndex[T any](w io.Writer, keyWidth int, meta any, rows map[string]T) error {
	b, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("fixtab: metadata: %w", err)
	}
	return EncodeRows(w, keyWidth, string(b), rows)
}

// OpenIndex opens a table written by EncodeIndex in place and decodes its
// metadata into meta, a pointer.
func OpenIndex[T any](data string, meta any) (*Rows[T], error) {
	rows, err := OpenRows[T](data)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(rows.Meta()), meta); err != nil {
		return nil, fmt.Errorf("fixtab: metadata: %w", err)
	}
	return rows, nil
}

// NewIndex encodes rows and opens the result: the Rows of an index built from
// Go values (a test stub, a JSON document) rather than read in place.
func NewIndex[T any](keyWidth int, meta any, rows map[string]T) (*Rows[T], error) {
	var buf bytes.Buffer
	if err := EncodeIndex(&buf, keyWidth, meta, rows); err != nil {
		return nil, err
	}
	return OpenRows[T](buf.String())
}

// Prefix returns the rows [lo, hi) whose key starts with prefix, in key order.
func (r *Rows[T]) Prefix(prefix string) (lo, hi int) {
	if r == nil {
		return 0, 0
	}
	return r.t.Prefix(prefix)
}
