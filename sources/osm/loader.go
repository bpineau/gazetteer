package osm

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/fixtab"
)

//go:embed data/osm_transit_stations.fxt
var embedded string

const processedName = "osm_transit_stations.fxt"

// catalogMeta is the JSON metadata stored in osm_transit_stations.fxt.
type catalogMeta struct {
	SchemaVersion int       `json:"schema_version"`
	FetchedAt     time.Time `json:"fetched_at"`
	BBox          string    `json:"bbox"`
}

// stationRow is the flat fixed-width record stored in osm_transit_stations.fxt,
// ordered by non-decreasing Lat so range lookups binary-search in O(log N).
type stationRow struct {
	OSMType string
	OSMID   int64
	Lat     float64
	Lon     float64
	Name    string
	Type    string
	Lines   string
}

// set binds the embedded baseline station catalog to the datadir/refresh
// pipeline. Unlike the file-download Sources, osm's refresh Transform has no
// static raw input: it rebuilds the catalog from a live Overpass refresh
// (one query per department), using the HTTP client dataset.Refresh injects
// into the context.
var set = dataset.Set{
	Source:    Name,
	Version:   Version,
	Embed:     dataset.InPlace{Name: processedName, Data: embedded},
	Processed: dataset.File{Name: processedName},
	Transform: transform,
	Validate:  validate,
}

var (
	catalogOnce  sync.Once
	catalogCache *Catalog
	catalogErr   error
)

// Load returns the station catalog, resolving the processed artifact from
// dir (the datadir) with a fallback to the embedded baseline and opening it
// in place once. The dir from the first call wins for the process lifetime.
// A catalog present neither in the datadir nor embedded yields an empty
// catalog - the Source then relies on its live Overpass fallback (when
// configured).
func Load(dir string) (*Catalog, error) {
	catalogOnce.Do(func() {
		data, err := set.ReadString(dir)
		if errors.Is(err, dataset.ErrUnavailable) {
			catalogCache = &Catalog{}
			return
		}
		if err != nil {
			catalogErr = fmt.Errorf("osm: open catalog: %w", err)
			return
		}
		cat, err := parseCatalogFxt(data)
		if err != nil {
			catalogErr = err
			return
		}
		catalogCache = cat
	})
	return catalogCache, catalogErr
}

// parseCatalogFxt opens a latitude-sorted osm_transit_stations.fxt table in place.
func parseCatalogFxt(data string) (*Catalog, error) {
	ft, err := fixtab.Open(data)
	if err != nil {
		return nil, fmt.Errorf("osm: open catalog fixtab: %w", err)
	}
	var meta catalogMeta
	if m := ft.Meta(); m != "" {
		if err := json.Unmarshal([]byte(m), &meta); err != nil {
			return nil, fmt.Errorf("osm: parse catalog meta: %w", err)
		}
	}
	colOSMType, ok1 := ft.Column("OSMType")
	colOSMID, ok2 := ft.Column("OSMID")
	colLat, ok3 := ft.Column("Lat")
	colLon, ok4 := ft.Column("Lon")
	colName, ok5 := ft.Column("Name")
	colType, ok6 := ft.Column("Type")
	colLines, ok7 := ft.Column("Lines")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
		return nil, errors.New("osm: catalog fixtab missing required columns")
	}
	return &Catalog{
		SchemaVersion: meta.SchemaVersion,
		FetchedAt:     meta.FetchedAt,
		BBox:          meta.BBox,
		fxt:           ft,
		colOSMType:    colOSMType,
		colOSMID:      colOSMID,
		colLat:        colLat,
		colLon:        colLon,
		colName:       colName,
		colType:       colType,
		colLines:      colLines,
	}, nil
}

// encodeStationsFxt writes stations and metadata as a latitude-sorted fixtab table.
func encodeStationsFxt(dst io.Writer, meta catalogMeta, stations []Station) error {
	sorted := slices.Clone(stations)
	slices.SortFunc(sorted, func(a, b Station) int {
		return cmp.Or(
			cmp.Compare(a.Lat, b.Lat),
			cmp.Compare(a.Lon, b.Lon),
			cmp.Compare(a.OSMID, b.OSMID),
			strings.Compare(a.OSMType, b.OSMType),
		)
	})
	rows := make(map[string]stationRow, len(sorted))
	for i, st := range sorted {
		rows[fmt.Sprintf("%06d", i)] = stationRow{
			OSMType: st.OSMType,
			OSMID:   st.OSMID,
			Lat:     st.Lat,
			Lon:     st.Lon,
			Name:    st.Name,
			Type:    string(st.Type),
			Lines:   strings.Join(st.Lines, "|"),
		}
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("osm: marshal catalog meta: %w", err)
	}
	return fixtab.EncodeRows(dst, 6, string(metaBytes), rows)
}

// encodeCatalogFxt writes cat as a latitude-sorted fixtab table.
func encodeCatalogFxt(dst io.Writer, cat *Catalog) error {
	if cat == nil {
		return errors.New("osm: encode nil catalog")
	}
	stations := make([]Station, cat.Len())
	for i := range stations {
		stations[i] = cat.At(i)
	}
	return encodeStationsFxt(dst, catalogMeta{
		SchemaVersion: cat.SchemaVersion,
		FetchedAt:     cat.FetchedAt,
		BBox:          cat.BBox,
	}, stations)
}

// transform rebuilds the catalog from a live Overpass refresh (one query per
// metropolitan department) and writes it as a latitude-sorted fixtab table.
// It uses the HTTP client dataset.Refresh injects into ctx.
func transform(ctx context.Context, _ dataset.RawSet, dst io.Writer) error {
	c := dataset.HTTPClient(ctx)
	if c == nil {
		return errors.New("osm: refresh requires an HTTP client (none in context)")
	}
	cat, err := RefreshCatalogFromOverpassByDepts(ctx, NewHTTPOverpassFetcher(c, ""), nil)
	if err != nil {
		return fmt.Errorf("osm: overpass refresh: %w", err)
	}
	return encodeCatalogFxt(dst, cat)
}

// validate gates publication: the rebuilt catalog must parse, carry stations,
// and be sorted by non-decreasing latitude.
func validate(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	cat, err := parseCatalogFxt(string(b))
	if err != nil {
		return err
	}
	if cat == nil || cat.Len() == 0 {
		return errors.New("osm: validated catalog has no stations")
	}
	for i := 1; i < cat.Len(); i++ {
		prev, _ := cat.fxt.Float(i-1, cat.colLat)
		cur, _ := cat.fxt.Float(i, cat.colLat)
		if prev > cur {
			return fmt.Errorf("osm: catalog not sorted by latitude at row %d (%v > %v)", i, prev, cur)
		}
	}
	return nil
}
