package sensible

import (
	"context"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/geopoly"
)

// TestNearby_LongEdge is the regression for the vertex-vs-edge distance. The
// Lunel/Mauguio QRR has a 2 234 m boundary edge; a point 50 m outside it is
// 1 100 m from the nearest vertex, so the old vertex reading placed it outside
// the 400 m NearbyMeters window and the Source answered "no sensitive zone
// nearby" about a perimeter 50 m away.
func TestNearby_LongEdge(t *testing.T) {
	t.Parallel()
	lat, lon := 43.576881, 4.061569
	res, err := Query(context.Background(), Options{}, gazetteer.Listing{Lat: &lat, Lon: &lon})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.In) != 0 {
		t.Fatalf("point is outside every perimeter, got In = %+v", res.In)
	}
	var hit *Zone
	for i := range res.Nearby {
		if res.Nearby[i].Name == "Lunel/Mauguio" {
			hit = &res.Nearby[i]
		}
	}
	if hit == nil {
		t.Fatalf("Lunel/Mauguio absent from Nearby = %+v; it is ~50 m away", res.Nearby)
	}
	if hit.DistanceM <= 0 || hit.DistanceM > 150 {
		t.Errorf("DistanceM = %d m, want the real edge distance (~50), not a vertex reading", hit.DistanceM)
	}
}

// TestNearby_EdgeAt399_6m pins that the bounding-box prefilter agrees with
// geopoly.BoundaryDistanceM on the meters-per-degree-latitude constant. Before
// sharing geopoly.MetersPerDegreeLat, expand() used 111_320 m/deg while
// BoundaryDistanceM used 111_132 m/deg, silently dropping points at 399.6 m.
func TestNearby_EdgeAt399_6m(t *testing.T) {
	t.Parallel()
	ring := geopoly.Ring{
		{Lon: 2.00, Lat: 48.00},
		{Lon: 2.01, Lat: 48.00},
		{Lon: 2.01, Lat: 48.01},
		{Lon: 2.00, Lat: 48.01},
		{Lon: 2.00, Lat: 48.00},
	}
	mp := geopoly.MultiPolygon{{ring}}
	idx := &Index{
		feats: []feature{{
			code: "TEST",
			zone: Zone{Name: "TestZone", Kind: KindQRR},
			bbox: geopoly.BBox{MinLon: 2.00, MinLat: 48.00, MaxLon: 2.01, MaxLat: 48.01},
			mp:   mp,
		}},
	}
	// Exactly 399.6 m due south of lat=48.00 under geopoly's 111_132 m/deg.
	lat := 48.00 - 399.6/111_132.0
	lon := 2.005
	res, err := Query(context.Background(), Options{Index: idx}, gazetteer.Listing{Lat: &lat, Lon: &lon})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(res.Nearby) != 1 || res.Nearby[0].Name != "TestZone" {
		t.Fatalf("Nearby = %+v, want [TestZone] at ~399.6 m (<= %v m)", res.Nearby, NearbyMeters)
	}
}
