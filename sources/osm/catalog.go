package osm

import (
	"bytes"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/bpineau/gazetteer/helpers/fixtab"
	"github.com/bpineau/gazetteer/helpers/geopoly"
)

// CatalogSchemaVersion is bumped whenever the persisted catalog metadata or
// row schema changes. v2 adds the per-station lines field populated by
// AttachLinesFromRoutes.
const CatalogSchemaVersion = 2

// RefreshAfter is the cache lifetime for the on-disk catalog. The OSM
// data is updated continuously, but new metro / RER stations are rare
// (one or two per year nationwide) and a monthly refresh comfortably
// captures that churn. The MVP requirement is "1x per month max".
const RefreshAfter = 30 * 24 * time.Hour

// Catalog is the snapshot of every train-class station in metropolitan France,
// loaded once at process start. Always backed by a latitude-sorted fixtab
// table opened in place (zero heap decode, O(log N) latitude binary search);
// use NewCatalog to build one from an in-memory slice. A zero &Catalog{} is
// valid and empty (Len() == 0).
type Catalog struct {
	SchemaVersion int       `json:"schema_version"`
	FetchedAt     time.Time `json:"fetched_at"`
	BBox          string    `json:"bbox"`

	fxt        *fixtab.Table
	colOSMType int
	colOSMID   int
	colLat     int
	colLon     int
	colName    int
	colType    int
	colLines   int
}

// NewCatalog builds an in-memory fixtab-backed Catalog from stations, sorting
// them by (Lat, Lon, OSMID, OSMType) and stamping SchemaVersion with
// CatalogSchemaVersion.
func NewCatalog(fetchedAt time.Time, bbox string, stations []Station) (*Catalog, error) {
	var buf bytes.Buffer
	meta := catalogMeta{
		SchemaVersion: CatalogSchemaVersion,
		FetchedAt:     fetchedAt,
		BBox:          bbox,
	}
	if err := encodeStationsFxt(&buf, meta, stations); err != nil {
		return nil, err
	}
	return parseCatalogFxt(buf.String())
}

// Len returns the number of stations in the catalog (0 on nil or empty).
func (c *Catalog) Len() int {
	if c == nil || c.fxt == nil {
		return 0
	}
	return c.fxt.Len()
}

// At returns station i (0 <= i < c.Len()), ordered by (Lat, Lon, OSMID, OSMType).
func (c *Catalog) At(i int) Station {
	osmType, _ := c.fxt.String(i, c.colOSMType)
	osmID, _ := c.fxt.Int(i, c.colOSMID)
	lat, _ := c.fxt.Float(i, c.colLat)
	lon, _ := c.fxt.Float(i, c.colLon)
	name, _ := c.fxt.String(i, c.colName)
	typ, _ := c.fxt.String(i, c.colType)
	linesRaw, _ := c.fxt.String(i, c.colLines)
	var lines []string
	if linesRaw != "" {
		lines = strings.Split(linesRaw, "|")
	}
	return Station{
		OSMType: osmType,
		OSMID:   osmID,
		Lat:     lat,
		Lon:     lon,
		Name:    name,
		Type:    TransitType(typ),
		Lines:   lines,
	}
}

// ForEachNear invokes fn for every station whose haversine distance to
// (lat, lon) is <= maxMeters (stopping early if fn returns false). Stations
// are visited in (Lat, Lon, OSMID, OSMType) order by binary-searching the
// [lat-dLat, lat+dLat] slice of the fixtab table.
func (c *Catalog) ForEachNear(lat, lon, maxMeters float64, fn func(st Station, distM float64) bool) {
	if c == nil || c.fxt == nil || c.fxt.Len() == 0 || maxMeters <= 0 {
		return
	}
	if lat == 0 && lon == 0 {
		return
	}
	dLat := maxMeters / geopoly.MetersPerDegreeLat * 1.1
	dLon := dLat / math.Max(math.Cos(lat*math.Pi/180), 0.01)

	n := c.fxt.Len()
	minLat, maxLat := lat-dLat, lat+dLat
	lo := sort.Search(n, func(i int) bool {
		l, _ := c.fxt.Float(i, c.colLat)
		return l >= minLat
	})
	for i := lo; i < n; i++ {
		stLat, _ := c.fxt.Float(i, c.colLat)
		if stLat > maxLat {
			break
		}
		stLon, _ := c.fxt.Float(i, c.colLon)
		dl := math.Abs(stLon - lon)
		if dl > 180 {
			dl = 360 - dl
		}
		if dl > dLon {
			continue
		}
		d := HaversineMeters(lat, lon, stLat, stLon)
		if d > maxMeters {
			continue
		}
		if !fn(c.At(i), d) {
			return
		}
	}
}

// IsFresh reports whether the catalog is younger than RefreshAfter and
// has at least one station - the two preconditions the refresh
// scheduler uses to skip a network round-trip.
func (c *Catalog) IsFresh(now time.Time) bool {
	if c == nil || c.Len() == 0 {
		return false
	}
	return now.Sub(c.FetchedAt) < RefreshAfter
}

// NearestStation returns the station closest to (lat, lon) by
// great-circle distance, the haversine value in metres, and the
// derived walking distance in metres (sinuosity-scaled). Ties on exact
// haversine distance pick the first station in (Lat, Lon, OSMID, OSMType)
// order. Returns (nil, 0, 0) when the catalog is empty or the input
// coordinates are the (0, 0) sentinel.
//
// Equivalent to NearestStationWithinMeters(lat, lon, 0) - no proximity
// cap - kept for back-compat and tests. Production callers should use
// NearestStationWithinMeters so DOM-TOM auctions and remote rural
// points stop matching catalog stations thousands of kilometres away.
func (c *Catalog) NearestStation(lat, lon float64) (st *Station, haversineMeters float64, walkMeters int) {
	return c.NearestStationWithinMeters(lat, lon, 0)
}

// NearestStationWithinMeters returns the catalog station closest to
// (lat, lon) provided its great-circle distance is <= maxHaversineMeters.
// A non-positive cap disables the bound (back-compat with the original
// NearestStation API). When even the nearest station is past the cap
// (for example DOM-TOM points against a metropolitan-France catalog, or
// remote rural points), returns (nil, 0, 0). Ties on exact haversine
// distance pick the first station in (Lat, Lon, OSMID, OSMType) order.
//
// Returns (nil, 0, 0) on an empty/nil catalog or the (0, 0) sentinel.
func (c *Catalog) NearestStationWithinMeters(lat, lon float64, maxHaversineMeters float64) (st *Station, haversineMeters float64, walkMeters int) {
	if c == nil || c.fxt == nil || c.fxt.Len() == 0 {
		return nil, 0, 0
	}
	if lat == 0 && lon == 0 {
		return nil, 0, 0
	}
	if maxHaversineMeters > 0 {
		var best Station
		found := false
		bestDist := 0.0
		c.ForEachNear(lat, lon, maxHaversineMeters, func(cand Station, d float64) bool {
			if !found || d < bestDist {
				best = cand
				bestDist = d
				found = true
			}
			return true
		})
		if !found {
			return nil, 0, 0
		}
		return &best, bestDist, WalkingMetersFromHaversine(bestDist)
	}

	n := c.fxt.Len()
	bestIdx := -1
	bestDist := -1.0
	for i := range n {
		stLat, _ := c.fxt.Float(i, c.colLat)
		stLon, _ := c.fxt.Float(i, c.colLon)
		d := HaversineMeters(lat, lon, stLat, stLon)
		if bestIdx == -1 || d < bestDist {
			bestIdx = i
			bestDist = d
		}
	}
	if bestIdx == -1 {
		return nil, 0, 0
	}
	picked := c.At(bestIdx)
	return &picked, bestDist, WalkingMetersFromHaversine(bestDist)
}
