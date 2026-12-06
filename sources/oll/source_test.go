package oll

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
)

// TestLoad smokes the embedded snapshot.
func TestLoad(t *testing.T) {
	t.Parallel()
	idx, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := idx.CommuneCount(); got < 1000 {
		t.Errorf("CommuneCount = %d, want ≥ 1000 (national coverage)", got)
	}
}

// TestQuery_NationalCities spot-checks the join in a few non-IDF agglomerations.
func TestQuery_NationalCities(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, insee string
	}{
		{"Lyon 1er", "69381"},
		{"Nice", "06088"},
		{"Toulouse", "31555"},
		{"Lille", "59350"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := Query(context.Background(), Options{}, gazetteer.Listing{
				INSEE: c.insee, PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
			})
			if err != nil {
				t.Fatalf("Query: %v", err)
			}
			if res.IsEmpty() {
				t.Fatalf("%s (%s): empty, want an observed rent", c.name, c.insee)
			}
			if res.ObservedMedianEURPerM2 < 8 || res.ObservedMedianEURPerM2 > 35 {
				t.Errorf("%s: median %.1f €/m² out of sane range", c.name, res.ObservedMedianEURPerM2)
			}
			if res.SampleSize <= 0 {
				t.Errorf("%s: sample size %d", c.name, res.SampleSize)
			}
		})
	}
}

// TestQuery_Banlieue resolves a Saint-Denis 2-room flat to its observed rent.
func TestQuery_Banlieue(t *testing.T) {
	t.Parallel()
	res, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "93066", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.IsEmpty() {
		t.Fatalf("empty result for Saint-Denis T2")
	}
	if res.Evidence.AggloCode != "L7502" || res.Evidence.ZoneID != "5" {
		t.Errorf("resolved to agglo %q zone %q, want L7502/5", res.Evidence.AggloCode, res.Evidence.ZoneID)
	}
	if res.Pieces != 2 {
		t.Errorf("Pieces = %d, want 2", res.Pieces)
	}
	if res.ObservedMedianEURPerM2 < 10 || res.ObservedMedianEURPerM2 > 30 {
		t.Errorf("median = %.1f, want a sane €/m² in [10,30]", res.ObservedMedianEURPerM2)
	}
	if res.ObservedQ1EURPerM2 > res.ObservedMedianEURPerM2 || res.ObservedMedianEURPerM2 > res.ObservedQ3EURPerM2 {
		t.Errorf("quartile order broken: q1=%.1f med=%.1f q3=%.1f", res.ObservedQ1EURPerM2, res.ObservedMedianEURPerM2, res.ObservedQ3EURPerM2)
	}
	if res.SampleSize <= 0 || res.Confidence == ConfidenceNone {
		t.Errorf("sample/confidence = %d/%q, want populated", res.SampleSize, res.Confidence)
	}
	// RentEstimate feeds the appraisal layer.
	est := res.RentEstimate()
	if est.EurPerM2Cents <= 0 {
		t.Errorf("RentEstimate cents = %d, want > 0", est.EurPerM2Cents)
	}
}

// TestQuery_NoRooms falls back to the zone-level all-sizes aggregate when the
// listing carries no room count, so OLL still contributes a reading.
func TestQuery_NoRooms(t *testing.T) {
	t.Parallel()
	res, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "93066", PropertyType: gazetteer.PropertyApartment,
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.IsEmpty() {
		t.Fatalf("empty result for Saint-Denis without rooms; want zone aggregate")
	}
	if res.Pieces != 0 {
		t.Errorf("Pieces = %d, want 0 (all-sizes aggregate)", res.Pieces)
	}
	if res.Evidence.ZoneID != "5" || res.ObservedMedianEURPerM2 <= 0 {
		t.Errorf("aggregate resolve failed: zone %q median %.1f", res.Evidence.ZoneID, res.ObservedMedianEURPerM2)
	}
}

// TestQuery_RoomsGradient checks the observed €/m² falls as rooms grow (a known
// property of the rent surface) within a single zone.
func TestQuery_RoomsGradient(t *testing.T) {
	t.Parallel()
	var prev float64
	for rooms := 1; rooms <= 4; rooms++ {
		res, err := Query(context.Background(), Options{}, gazetteer.Listing{
			INSEE: "93066", PropertyType: gazetteer.PropertyApartment, Rooms: new(rooms),
		})
		if err != nil {
			t.Fatalf("Query rooms=%d: %v", rooms, err)
		}
		if res.IsEmpty() {
			continue
		}
		if prev != 0 && res.ObservedMedianEURPerM2 > prev+0.5 {
			t.Errorf("rooms=%d median %.1f > rooms=%d %.1f (€/m² should not rise with size)", rooms, res.ObservedMedianEURPerM2, rooms-1, prev)
		}
		prev = res.ObservedMedianEURPerM2
	}
}

// TestQuery_OutOfPerimeter returns empty for a commune covered by no OLL
// observatory (a rural Creuse commune).
func TestQuery_OutOfPerimeter(t *testing.T) {
	t.Parallel()
	res, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "23096", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !res.IsEmpty() {
		t.Errorf("IsEmpty() = false, want true for an uncovered rural commune")
	}
}

// TestQuery_Skips covers the prerequisite skips.
func TestQuery_Skips(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		l    gazetteer.Listing
		want error
	}{
		{"no insee", gazetteer.Listing{PropertyType: gazetteer.PropertyApartment, Rooms: new(2)}, gazetteer.ErrInsufficientInputs},
		{"land", gazetteer.Listing{INSEE: "93066", PropertyType: gazetteer.PropertyLand, Rooms: new(2)}, gazetteer.ErrUnsupportedPropertyType},
		{"commercial", gazetteer.Listing{INSEE: "93066", PropertyType: gazetteer.PropertyCommercial, Rooms: new(2)}, gazetteer.ErrUnsupportedPropertyType},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Query(context.Background(), Options{}, c.l); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
		})
	}
}

// TestQuery_MultiZoneCommune verifies the multi-zone rule:
//   - Lyon 1er (69381, spanning zones 1 and 2 with 5 and 6 IRIS) without IRIS
//     blends ONLY zones 1 and 2 with IRIS weights 5/11 and 6/11 (hand-checked
//     against both zone cells, lowered confidence, explicit Evidence).
//   - Tours (37261) with a Zone 1 IRIS (372610102) resolves to exact Zone 1
//     with full confidence.
//   - A mono-zone commune (Saint-Denis 93066) stays unchanged.
//   - A multi-zone commune without IRIS where one zone lacks a 4-piece cell
//     renormalizes weights over the remaining zones; when no zone has a 4-piece
//     cell (Bordeaux 33063), it falls back to 0-piece with the same weighting.
func TestQuery_MultiZoneCommune(t *testing.T) {
	t.Parallel()

	// 1) Lyon 1er without IRIS at pieces=0 (5 IRIS in Zone 1, 6 IRIS in Zone 2).
	// Zone 1 p0: median=14.4, relet=15.2, q1=12.4, q3=16.3, surf=68, n=3235
	// Zone 2 p0: median=14.0, relet=14.9, q1=12.3, q3=16.1, surf=58, n=4158
	// Weighted (5/11, 6/11):
	//   median = round1((5*14.4 + 6*14.0)/11) = round1(156.0/11) = 14.2
	//   relet  = round1((5*15.2 + 6*14.9)/11) = round1(165.4/11) = 15.0
	//   q1     = round1((5*12.4 + 6*12.3)/11) = round1(135.8/11) = 12.3
	//   q3     = round1((5*16.3 + 6*16.1)/11) = round1(178.1/11) = 16.2
	//   surf   = round((5*68 + 6*58)/11)      = round(688/11)    = 63
	//   n      = 3235 + 4158                  = 7393
	lyonP0, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "69381", PropertyType: gazetteer.PropertyApartment,
	})
	if err != nil {
		t.Fatalf("Lyon 1er p0: %v", err)
	}
	if lyonP0.IsEmpty() {
		t.Fatal("Lyon 1er p0 returned empty")
	}
	if lyonP0.ObservedMedianEURPerM2 != 14.2 {
		t.Errorf("Lyon 1er p0 median = %.1f, want 14.2 (between 14.0 and 14.4)", lyonP0.ObservedMedianEURPerM2)
	}
	if lyonP0.ObservedMedianEURPerM2 < 14.0 || lyonP0.ObservedMedianEURPerM2 > 14.4 {
		t.Errorf("Lyon 1er p0 median %.1f outside [14.0, 14.4]", lyonP0.ObservedMedianEURPerM2)
	}
	if lyonP0.ObservedRecentMedianEURPerM2 != 15.0 {
		t.Errorf("Lyon 1er p0 relet = %.1f, want 15.0", lyonP0.ObservedRecentMedianEURPerM2)
	}
	if lyonP0.ObservedQ1EURPerM2 != 12.3 || lyonP0.ObservedQ3EURPerM2 != 16.2 {
		t.Errorf("Lyon 1er p0 quartiles = (%.1f, %.1f), want (12.3, 16.2)", lyonP0.ObservedQ1EURPerM2, lyonP0.ObservedQ3EURPerM2)
	}
	if lyonP0.AvgSurfaceM2 != 63 {
		t.Errorf("Lyon 1er p0 surface = %.1f, want 63", lyonP0.AvgSurfaceM2)
	}
	if lyonP0.SampleSize != 7393 {
		t.Errorf("Lyon 1er p0 sample size = %d, want 7393", lyonP0.SampleSize)
	}
	if lyonP0.Evidence.AggloCode != "L6900" || lyonP0.Evidence.ZoneID != "" || lyonP0.Zone != "" {
		t.Errorf("Lyon 1er p0 zone = (%q, %q, %q), want L6900 with empty ZoneID/Zone",
			lyonP0.Evidence.AggloCode, lyonP0.Evidence.ZoneID, lyonP0.Zone)
	}
	if !lyonP0.Evidence.MultiZone || !slices.Equal(lyonP0.Evidence.MultiZoneIDs, []string{"1", "2"}) {
		t.Errorf("Lyon 1er p0 multi-zone evidence = (%v, %v), want (true, [1 2])",
			lyonP0.Evidence.MultiZone, lyonP0.Evidence.MultiZoneIDs)
	}
	if math.Abs(lyonP0.Evidence.MultiZoneWeights["1"]-5.0/11.0) > 1e-9 ||
		math.Abs(lyonP0.Evidence.MultiZoneWeights["2"]-6.0/11.0) > 1e-9 {
		t.Errorf("Lyon 1er p0 weights = %v, want {1: 5/11, 2: 6/11}", lyonP0.Evidence.MultiZoneWeights)
	}
	if !strings.Contains(lyonP0.Evidence.Note, "not a true commune median") {
		t.Errorf("Lyon 1er p0 Evidence.Note = %q, want weighted-median disclaimer", lyonP0.Evidence.Note)
	}
	if lyonP0.Confidence != ConfidenceMedium {
		t.Errorf("Lyon 1er p0 Confidence = %q, want lowered %q", lyonP0.Confidence, ConfidenceMedium)
	}
	if got := lyonP0.RentEstimate().Method; got != "oll_L6900_zones_p0_relet" {
		t.Errorf("Lyon 1er p0 RentEstimate.Method = %q, want oll_L6900_zones_p0_relet", got)
	}

	// 2) Tours WITH a Zone 1 IRIS (372610102) -> exact Zone 1.
	z1, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "37261", IRIS: "372610102", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Tours with IRIS: %v", err)
	}
	if z1.IsEmpty() {
		t.Fatal("Tours with Zone 1 IRIS returned empty")
	}
	if z1.Evidence.ZoneID != "1" || z1.Evidence.IRIS != "372610102" || z1.Evidence.MultiZone || len(z1.Evidence.MultiZoneWeights) != 0 {
		t.Errorf("Tours with IRIS evidence = %+v, want ZoneID=1 IRIS=372610102 MultiZone=false", z1.Evidence)
	}
	if z1.Confidence != ConfidenceHigh {
		t.Errorf("Tours with IRIS Confidence = %q, want %q", z1.Confidence, ConfidenceHigh)
	}
	if got := z1.RentEstimate().Method; got != "oll_L3700_z1_p2_relet" {
		t.Errorf("Tours with IRIS Method = %q, want oll_L3700_z1_p2_relet", got)
	}
	toursNoIRIS, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "37261", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Tours no-IRIS: %v", err)
	}
	if z1.ObservedMedianEURPerM2 <= toursNoIRIS.ObservedMedianEURPerM2 {
		t.Errorf("Tours Zone 1 median %.1f should exceed weighted Tours median %.1f",
			z1.ObservedMedianEURPerM2, toursNoIRIS.ObservedMedianEURPerM2)
	}

	// 3) Mono-zone commune (Saint-Denis 93066) stays unchanged.
	mono, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "93066", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Saint-Denis: %v", err)
	}
	if mono.Evidence.ZoneID != "5" || mono.Evidence.MultiZone || mono.Confidence != ConfidenceHigh {
		t.Errorf("mono-zone Saint-Denis changed: zone=%q multi=%v conf=%q",
			mono.Evidence.ZoneID, mono.Evidence.MultiZone, mono.Confidence)
	}

	// 4) Multi-zone commune without IRIS where one zone lacks the 4-piece cell:
	// weights renormalize across the remaining zones with a 4-piece cell.
	synthRaw, err := json.Marshal(processed{
		Agglos: []aggloData{{
			Code: "LTEST",
			Name: "Test Agglo",
			Year: 2025,
			Zones: []zoneRow{
				{INSEE: "99001", MultiZones: []string{"1", "2", "3"}},
			},
			IRISZones: []irisZoneRow{
				{IRIS: "990010101", Zone: "1", Label: "Z1"},
				{IRIS: "990010102", Zone: "1", Label: "Z1"},
				{IRIS: "990010201", Zone: "2", Label: "Z2"},
				{IRIS: "990010202", Zone: "2", Label: "Z2"},
				{IRIS: "990010203", Zone: "2", Label: "Z2"},
				{IRIS: "990010301", Zone: "3", Label: "Z3"},
				{IRIS: "990010302", Zone: "3", Label: "Z3"},
				{IRIS: "990010303", Zone: "3", Label: "Z3"},
				{IRIS: "990010304", Zone: "3", Label: "Z3"},
				{IRIS: "990010305", Zone: "3", Label: "Z3"},
			},
			Rents: []rentRow{
				// Zone 1 and Zone 2 have 4-piece cells; Zone 3 only has 0-piece.
				{Zone: "1", Pieces: 4, OpenEnded: true, MedianEURPerM2: 15.0, ReletMedianEURPerM2: 16.0, Q1EURPerM2: 13.0, Q3EURPerM2: 17.0, SurfaceM2: 90, N: 40},
				{Zone: "2", Pieces: 4, OpenEnded: true, MedianEURPerM2: 10.0, ReletMedianEURPerM2: 11.0, Q1EURPerM2: 9.0, Q3EURPerM2: 12.0, SurfaceM2: 100, N: 30},
				{Zone: "1", Pieces: 0, MedianEURPerM2: 16.0, ReletMedianEURPerM2: 17.0, Q1EURPerM2: 14.0, Q3EURPerM2: 18.0, SurfaceM2: 60, N: 200},
				{Zone: "2", Pieces: 0, MedianEURPerM2: 12.0, ReletMedianEURPerM2: 13.0, Q1EURPerM2: 10.0, Q3EURPerM2: 14.0, SurfaceM2: 65, N: 180},
				{Zone: "3", Pieces: 0, MedianEURPerM2: 9.0, ReletMedianEURPerM2: 9.5, Q1EURPerM2: 8.0, Q3EURPerM2: 10.0, SurfaceM2: 70, N: 150},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal synthetic index: %v", err)
	}
	synthIdx, err := parseIndex(strings.NewReader(string(synthRaw)))
	if err != nil {
		t.Fatalf("parseIndex synthetic: %v", err)
	}
	partialP4, err := Query(context.Background(), Options{Index: synthIdx}, gazetteer.Listing{
		INSEE: "99001", PropertyType: gazetteer.PropertyApartment, Rooms: new(4),
	})
	if err != nil {
		t.Fatalf("synthetic p4: %v", err)
	}
	// Weights renormalized over Zone 1 (2 IRIS) and Zone 2 (3 IRIS): 0.4 and 0.6.
	// median = 0.4*15 + 0.6*10 = 12.0; relet = 0.4*16 + 0.6*11 = 13.0;
	// q1 = 0.4*13 + 0.6*9 = 10.6; q3 = 0.4*17 + 0.6*12 = 14.0;
	// surf = 0.4*90 + 0.6*100 = 96; n = 40 + 30 = 70.
	if partialP4.Pieces != 4 {
		t.Errorf("partial p4 Pieces = %d, want 4", partialP4.Pieces)
	}
	if partialP4.ObservedMedianEURPerM2 != 12.0 || partialP4.ObservedRecentMedianEURPerM2 != 13.0 {
		t.Errorf("partial p4 median/relet = (%.1f, %.1f), want (12.0, 13.0)",
			partialP4.ObservedMedianEURPerM2, partialP4.ObservedRecentMedianEURPerM2)
	}
	if partialP4.ObservedQ1EURPerM2 != 10.6 || partialP4.ObservedQ3EURPerM2 != 14.0 || partialP4.AvgSurfaceM2 != 96 {
		t.Errorf("partial p4 q1/q3/surf = (%.1f, %.1f, %.1f), want (10.6, 14.0, 96)",
			partialP4.ObservedQ1EURPerM2, partialP4.ObservedQ3EURPerM2, partialP4.AvgSurfaceM2)
	}
	if partialP4.SampleSize != 70 {
		t.Errorf("partial p4 N = %d, want 70", partialP4.SampleSize)
	}
	if len(partialP4.Evidence.MultiZoneWeights) != 2 ||
		math.Abs(partialP4.Evidence.MultiZoneWeights["1"]-0.4) > 1e-9 ||
		math.Abs(partialP4.Evidence.MultiZoneWeights["2"]-0.6) > 1e-9 {
		t.Errorf("partial p4 weights = %v, want {1: 0.4, 2: 0.6}", partialP4.Evidence.MultiZoneWeights)
	}
	if !slices.Equal(partialP4.Evidence.MultiZoneIDs, []string{"1", "2", "3"}) {
		t.Errorf("partial p4 MultiZoneIDs = %v, want [1 2 3]", partialP4.Evidence.MultiZoneIDs)
	}
	if partialP4.Confidence != ConfidenceMedium {
		t.Errorf("partial p4 Confidence = %q, want %q", partialP4.Confidence, ConfidenceMedium)
	}
	if got := partialP4.RentEstimate().Method; got != "oll_LTEST_zones_p4_relet" {
		t.Errorf("partial p4 Method = %q, want oll_LTEST_zones_p4_relet", got)
	}

	// 5) When NO zone has a 4-piece cell (Bordeaux 33063 in embedded snapshot),
	// it falls back to pieces=0 with the same IRIS-weighted blending.
	bdxP4, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "33063", PropertyType: gazetteer.PropertyApartment, Rooms: new(4),
	})
	if err != nil {
		t.Fatalf("Bordeaux p4: %v", err)
	}
	if bdxP4.IsEmpty() || bdxP4.Pieces != 0 || !bdxP4.Evidence.MultiZone || len(bdxP4.Evidence.MultiZoneWeights) != 4 {
		t.Errorf("Bordeaux p4 fallback = empty:%v pieces:%d multi:%v weights:%v, want pieces=0 4 weighted zones",
			bdxP4.IsEmpty(), bdxP4.Pieces, bdxP4.Evidence.MultiZone, bdxP4.Evidence.MultiZoneWeights)
	}
}
