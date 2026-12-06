package osm

import (
	"reflect"
	"testing"
	"time"
)

func mustNewCatalog(t *testing.T, fetchedAt time.Time, bbox string, stations []Station) *Catalog {
	t.Helper()
	cat, err := NewCatalog(fetchedAt, bbox, stations)
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	return cat
}

func TestCatalogIsFresh(t *testing.T) {
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	station := Station{OSMID: 1, Lat: 48.85, Lon: 2.35}

	cases := []struct {
		name string
		c    *Catalog
		want bool
	}{
		{"nil", nil, false},
		{"zero", &Catalog{FetchedAt: now}, false},
		{"empty", mustNewCatalog(t, now, "", nil), false},
		{"fresh", mustNewCatalog(t, now.Add(-time.Hour), "", []Station{station}), true},
		{"stale", mustNewCatalog(t, now.Add(-RefreshAfter-time.Hour), "", []Station{station}), false},
	}
	for _, c := range cases {
		if got := c.c.IsFresh(now); got != c.want {
			t.Errorf("%s: IsFresh = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestNearestStation(t *testing.T) {
	c := mustNewCatalog(t, time.Time{}, "", []Station{
		{OSMID: 1, Name: "Châtelet", Lat: 48.8583, Lon: 2.3470},
		{OSMID: 2, Name: "Part-Dieu", Lat: 45.7605, Lon: 4.8596},
	})

	st, meters, walk := c.NearestStation(48.8600, 2.3500)
	if st == nil || st.Name != "Châtelet" {
		t.Fatalf("NearestStation = %+v, want Châtelet", st)
	}
	if meters <= 0 || meters > 1000 {
		t.Errorf("haversine = %.0f m, want a few hundred metres", meters)
	}
	if walk < int(meters) {
		t.Errorf("walk = %d m must be >= haversine %.0f m (sinuosity)", walk, meters)
	}

	// The proximity cap refuses matches beyond it (DOM-TOM guard).
	if st, _, _ := c.NearestStationWithinMeters(16.24, -61.53, 5000); st != nil {
		t.Errorf("a Guadeloupe point must not match a metropolitan station, got %+v", st)
	}

	// (0, 0) sentinel and empty/nil catalog return nothing.
	if st, _, _ := c.NearestStation(0, 0); st != nil {
		t.Errorf("(0,0) sentinel must not match, got %+v", st)
	}
	var nilCat *Catalog
	if st, _, _ := nilCat.NearestStation(48.86, 2.35); st != nil {
		t.Errorf("nil catalog must not match, got %+v", st)
	}
	if st, _, _ := (&Catalog{}).NearestStation(48.86, 2.35); st != nil {
		t.Errorf("zero catalog must not match, got %+v", st)
	}
}

func TestNewCatalog_RoundTripAndTieBreak(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	in := []Station{
		{OSMType: "way", OSMID: 20, Lat: 48.85, Lon: 2.35, Name: "B", Type: TransitTypeRER, Lines: []string{"A", "B"}},
		{OSMType: "node", OSMID: 10, Lat: 48.85, Lon: 2.35, Name: "A", Type: TransitTypeMetro, Lines: []string{"1"}},
		{OSMType: "node", OSMID: 10, Lat: 45.76, Lon: 4.86, Name: "Lyon", Type: TransitTypeTrain},
	}
	cat := mustNewCatalog(t, ts, "france", in)

	if cat.SchemaVersion != CatalogSchemaVersion {
		t.Errorf("SchemaVersion = %d, want %d", cat.SchemaVersion, CatalogSchemaVersion)
	}
	if !cat.FetchedAt.Equal(ts) || cat.BBox != "france" {
		t.Errorf("meta = (%v, %q), want (%v, france)", cat.FetchedAt, cat.BBox, ts)
	}
	if cat.Len() != 3 {
		t.Fatalf("Len = %d, want 3", cat.Len())
	}

	// Order must be (Lat, Lon, OSMID, OSMType).
	if got := cat.At(0); got.Name != "Lyon" || got.Lines != nil {
		t.Errorf("At(0) = %+v, want Lyon with nil lines", got)
	}
	if got := cat.At(1); got.Name != "A" || !reflect.DeepEqual(got.Lines, []string{"1"}) {
		t.Errorf("At(1) = %+v, want A with lines [1]", got)
	}
	if got := cat.At(2); got.Name != "B" || !reflect.DeepEqual(got.Lines, []string{"A", "B"}) {
		t.Errorf("At(2) = %+v, want B with lines [A B]", got)
	}

	// Exact distance tie at (48.85, 2.35): both bounded and unbounded must pick
	// the first station in (Lat, Lon, OSMID, OSMType) order (OSMID 10 "A").
	if st, _, _ := cat.NearestStation(48.85, 2.35); st == nil || st.OSMID != 10 {
		t.Errorf("unbounded tie-break = %+v, want OSMID 10", st)
	}
	if st, _, _ := cat.NearestStationWithinMeters(48.85, 2.35, 1000); st == nil || st.OSMID != 10 {
		t.Errorf("bounded tie-break = %+v, want OSMID 10", st)
	}
}
