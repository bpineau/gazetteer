package communes

import (
	_ "embed"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/france.fxt
var franceFxt string

type communeRow struct {
	Dept string
	Lon  float64
	Lat  float64
	Name string
}

var (
	defaultOnce  sync.Once
	defaultTable *Table
	defaultErr   error
)

// Default returns the singleton Table opened in place from the embedded
// france.fxt table (no CSV parse or per-row heap allocation). Subsequent calls
// return the cached instance.
func Default() (*Table, error) {
	defaultOnce.Do(func() {
		defaultTable, defaultErr = openFxt(franceFxt)
	})
	return defaultTable, defaultErr
}

// MustDefault is the version that panics on error - handy from init() of
// downstream packages and from main programs.
func MustDefault() *Table {
	t, err := Default()
	if err != nil {
		panic("communes: load embedded: " + err.Error())
	}
	return t
}

func openTableFxt(data string) (*Table, error) {
	ft, err := fixtab.Open(data)
	if err != nil {
		return nil, fmt.Errorf("communes: open france.fxt: %w", err)
	}
	colDept, ok1 := ft.Column("Dept")
	colLon, ok2 := ft.Column("Lon")
	colLat, ok3 := ft.Column("Lat")
	colName, ok4 := ft.Column("Name")
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil, errors.New("communes: france.fxt missing required columns")
	}
	return &Table{
		fxt:     ft,
		colDept: colDept,
		colLon:  colLon,
		colLat:  colLat,
		colName: colName,
	}, nil
}

func openFxt(data string) (*Table, error) {
	t, err := openTableFxt(data)
	if err != nil {
		return nil, err
	}
	if t.fxt.Len() == 0 {
		return nil, errors.New("communes: empty france.fxt")
	}
	return t, nil
}

// encodeFranceCSV converts a france.csv stream (header `insee,dept,lon,lat,name`)
// into the prebuilt france.fxt layout. Used by the in-repo rebuild test.
func encodeFranceCSV(r io.Reader, dst io.Writer) error {
	cr := csv.NewReader(r)
	cr.ReuseRecord = true
	cr.FieldsPerRecord = -1
	first, err := cr.Read()
	if err != nil {
		return fmt.Errorf("communes: read header: %w", err)
	}
	if len(first) < 5 || first[0] != "insee" {
		return fmt.Errorf("communes: unexpected header %v", first)
	}
	rows := make(map[string]communeRow, 35500)
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("communes: parse row: %w", err)
		}
		if len(rec) < 5 || rec[0] == "" {
			continue
		}
		lon, err := strconv.ParseFloat(rec[2], 64)
		if err != nil {
			continue
		}
		lat, err := strconv.ParseFloat(rec[3], 64)
		if err != nil {
			continue
		}
		rows[rec[0]] = communeRow{
			Dept: rec[1],
			Lon:  lon,
			Lat:  lat,
			Name: rec[4],
		}
	}
	if len(rows) == 0 {
		return errors.New("communes: empty CSV")
	}
	return fixtab.EncodeRows(dst, 5, "", rows)
}
