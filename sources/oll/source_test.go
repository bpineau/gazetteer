package oll

import (
	"context"
	"errors"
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

// TestQuery_MultiZoneCommune_ToursAndMonoZone verifies the multi-zone rule:
//   - Tours (37261, spanning zones 1, 2, 3) without IRIS reads the L3700
//     agglo-level cell with lowered confidence and explicit Evidence.
//   - Tours with a Zone 1 IRIS (372610102) resolves to exact Zone 1 with full
//     confidence (confirming Zone 1 is retained in the artifact).
//   - A mono-zone commune (Saint-Denis 93066) stays unchanged.
func TestQuery_MultiZoneCommune_ToursAndMonoZone(t *testing.T) {
	t.Parallel()

	// 1) Tours without IRIS -> agglo-level fallback.
	agglo, err := Query(context.Background(), Options{}, gazetteer.Listing{
		INSEE: "37261", PropertyType: gazetteer.PropertyApartment, Rooms: new(2),
	})
	if err != nil {
		t.Fatalf("Tours no-IRIS: %v", err)
	}
	if agglo.IsEmpty() {
		t.Fatal("Tours no-IRIS returned empty, want agglo-level rent")
	}
	if agglo.Evidence.AggloCode != "L3700" || agglo.Evidence.ZoneID != "" || agglo.Zone != "" {
		t.Errorf("Tours no-IRIS zone = (%q, %q, %q), want agglo L3700 with empty ZoneID/Zone",
			agglo.Evidence.AggloCode, agglo.Evidence.ZoneID, agglo.Zone)
	}
	if !agglo.Evidence.MultiZone || !slices.Equal(agglo.Evidence.MultiZoneIDs, []string{"1", "2", "3"}) {
		t.Errorf("Tours no-IRIS multi-zone evidence = (%v, %v), want (true, [1 2 3])",
			agglo.Evidence.MultiZone, agglo.Evidence.MultiZoneIDs)
	}
	if agglo.Evidence.Note == "" {
		t.Error("Tours no-IRIS Evidence.Note is empty")
	}
	if agglo.Confidence != ConfidenceMedium {
		t.Errorf("Tours no-IRIS Confidence = %q, want lowered %q", agglo.Confidence, ConfidenceMedium)
	}
	if !strings.Contains(agglo.RentEstimate().Method, "_agglo_") {
		t.Errorf("RentEstimate.Method = %q, want _agglo_", agglo.RentEstimate().Method)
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
	if z1.Evidence.ZoneID != "1" || z1.Evidence.IRIS != "372610102" || z1.Evidence.MultiZone {
		t.Errorf("Tours with IRIS evidence = %+v, want ZoneID=1 IRIS=372610102 MultiZone=false", z1.Evidence)
	}
	if z1.Confidence != ConfidenceHigh {
		t.Errorf("Tours with IRIS Confidence = %q, want %q", z1.Confidence, ConfidenceHigh)
	}
	if z1.ObservedMedianEURPerM2 <= agglo.ObservedMedianEURPerM2 {
		t.Errorf("Tours Zone 1 median %.1f should exceed agglo median %.1f",
			z1.ObservedMedianEURPerM2, agglo.ObservedMedianEURPerM2)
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
}
