package rnc

import (
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/banx"
)

func f64(v float64) *float64 { return &v }

func idxFixture() *Index {
	return NewIndexForTest([]Entry{
		{Immatriculation: "AA1", INSEE: "75102", Lat: 48.8705, Lon: 2.3370, VoieNorm: normVoie("rue de gramont"), TypeSyndic: "professionnel", MandatEnCours: "Mandat en cours", LotsTotal: 39},
		{Immatriculation: "BB2", INSEE: "75102", Lat: 48.8690, Lon: 2.3400, VoieNorm: normVoie("avenue de l'opera"), MandatEnCours: "Pas de mandat en cours"},
	})
}

func TestMatch_GeoVoieHigh(t *testing.T) {
	t.Parallel()
	idx := idxFixture()
	// ~15 m from AA1, same (abbreviated) street.
	e, m, c, d := idx.match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.87052), Lon: f64(2.33702), Address: "20 r de gramont"})
	if e == nil || e.Immatriculation != "AA1" {
		t.Fatalf("want AA1, got %+v", e)
	}
	if m != MatchGeoVoie || c != ConfidenceHigh {
		t.Errorf("m=%q c=%q d=%.1f, want geo_voie/high", m, c, d)
	}
}

func TestMatch_GeoMediumNoStreet(t *testing.T) {
	t.Parallel()
	idx := idxFixture()
	// ~15 m from AA1 but no street given → medium, not high.
	e, m, c, _ := idx.match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.87052), Lon: f64(2.33702)})
	if e == nil || e.Immatriculation != "AA1" {
		t.Fatalf("want AA1, got %+v", e)
	}
	if m != MatchGeoVoie || c != ConfidenceMedium {
		t.Errorf("m=%q c=%q, want geo_voie/medium", m, c)
	}
}

func TestMatch_None_OtherCommune(t *testing.T) {
	t.Parallel()
	e, _, c, _ := idxFixture().match(gazetteer.Listing{INSEE: "93066", Address: "1 rue X"})
	if e != nil || c != ConfidenceNone {
		t.Errorf("want none, got %+v / %q", e, c)
	}
}

func TestMatch_None_TooFar(t *testing.T) {
	t.Parallel()
	// > 60 m from both copros → no geo match, no single street → none.
	e, _, c, _ := idxFixture().match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.9000), Lon: f64(2.4000)})
	if e != nil || c != ConfidenceNone {
		t.Errorf("want none, got %+v / %q", e, c)
	}
}

// The geo match names ONE building, the nearest copro within 60 m. A street
// centroid or a commune centre has a nearest copro too (the one mid-street,
// the one beside the mairie), which used to be returned as the listing's own
// at medium or high confidence. Only a house-number point may take the geo
// path; a coarser one falls to the street-only match, which answers only when
// the street is unambiguous.
func TestMatch_CoarsePointTakesNoGeoMatch(t *testing.T) {
	t.Parallel()
	idx := idxFixture()
	for _, p := range []banx.Precision{banx.PrecisionMunicipality, banx.PrecisionLocality, banx.PrecisionStreet} {
		e, m, c, _ := idx.match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.87052), Lon: f64(2.33702), CoordPrecision: p})
		if e != nil || m != MatchNone || c != ConfidenceNone {
			t.Errorf("precision %q: got %+v %q %q, want no match (no street to fall back on)", p, e, m, c)
		}
	}
	e, m, _, _ := idx.match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.87052), Lon: f64(2.33702), CoordPrecision: banx.PrecisionStreet, Address: "20 r de gramont"})
	if e == nil || e.Immatriculation != "AA1" || m != MatchVoie {
		t.Errorf("street precision with a street: got %+v %q, want AA1 by street", e, m)
	}
	if e, m, _, _ := idx.match(gazetteer.Listing{INSEE: "75102", Lat: f64(48.87052), Lon: f64(2.33702), CoordPrecision: banx.PrecisionHouseNumber}); e == nil || m != MatchGeoVoie {
		t.Errorf("house-number precision: got %+v %q, want the geo match", e, m)
	}
}

func TestMatch_CaseAccentAndHyphenInsensitive(t *testing.T) {
	t.Parallel()
	// Reproduce rows as stored in an already-built archive (mixed case,
	// accents, hyphens, and abbreviated leading "r").
	idx := NewIndexForTest([]Entry{
		{Immatriculation: "AA1", INSEE: "75102", Lat: 48.8705, Lon: 2.3370, VoieNorm: "de Gramont"},
		{Immatriculation: "AA2", INSEE: "75101", Lat: 48.8608, Lon: 2.3454, VoieNorm: "Saint-Honoré"},
		{Immatriculation: "AA3", INSEE: "75101", Lat: 48.8594, Lon: 2.3477, VoieNorm: "r saint-denis"},
		{Immatriculation: "AA4", INSEE: "75101", Lat: 48.8640, Lon: 2.3473, VoieNorm: "autre", VoiesComp: []string{"Mauconseil"}},
	})

	cases := []struct {
		name  string
		insee string
		lat   float64
		lon   float64
		addr  string
		want  string
	}{
		// Godoc example: "20 r de gramont" vs "Rue de Gramont".
		{"godoc example", "75102", 48.87052, 2.33702, "20 r de gramont", "AA1"},
		{"accented and hyphenated", "75101", 48.86081, 2.34541, "45 rue saint honore", "AA2"},
		{"ban mixed case vs archive lowercase r", "75101", 48.85941, 2.34771, "17 Rue Saint-Denis", "AA3"},
		{"complementary street case fold", "75101", 48.86401, 2.34731, "27 rue mauconseil", "AA4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, m, c, _ := idx.match(gazetteer.Listing{
				INSEE:          tc.insee,
				Lat:            f64(tc.lat),
				Lon:            f64(tc.lon),
				Address:        tc.addr,
				CoordPrecision: banx.PrecisionHouseNumber,
			})
			if e == nil || e.Immatriculation != tc.want {
				t.Fatalf("got %+v, want %s", e, tc.want)
			}
			if m != MatchGeoVoie || c != ConfidenceHigh {
				t.Errorf("m=%q c=%q, want geo_voie/high", m, c)
			}
		})
	}
}
