package gpe

import (
	"bytes"
	"context"
	"io"
	"testing"
)

type bytesRawSet struct{ b []byte }

func (r bytesRawSet) Open(string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(r.b)), nil
}

func TestTransform(t *testing.T) {
	t.Parallel()
	// IDFM projets_arrets_idf export shape: metro lines 15-18 kept, interchange
	// entries merged, bus/tram/non-GPE and zero-coord rows dropped.
	raw := `[
		{"nom_arret":"Nanterre - La Boule","mode":"métro","indice":"15","geo_point_2d":{"lon":2.2014,"lat":48.8877}},
		{"nom_arret":"Le Bourget","mode":"métro","indice":"17","geo_point_2d":{"lon":2.4221,"lat":48.9306}},
		{"nom_arret":"Le Bourget","mode":"métro","indice":"16","geo_point_2d":{"lon":2.4221,"lat":48.9306}},
		{"nom_arret":"Bus Altival","mode":"bus","indice":"15","geo_point_2d":{"lon":2.53,"lat":48.83}},
		{"nom_arret":"Line 11 ext","mode":"métro","indice":"11","geo_point_2d":{"lon":2.48,"lat":48.88}},
		{"nom_arret":"No coords","mode":"métro","indice":"18","geo_point_2d":{"lon":0,"lat":0}}
	]`
	var out bytes.Buffer
	if err := transform(context.Background(), bytesRawSet{[]byte(raw)}, &out); err != nil {
		t.Fatalf("transform: %v", err)
	}
	idx, err := parseIndex(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("parseIndex: %v", err)
	}
	if idx.Count() != 2 {
		t.Fatalf("Count = %d, want 2 (interchange merged, non-GPE and zero-coords dropped)", idx.Count())
	}
	// Code-sorted: le-bourget before nanterre-la-boule.
	if idx.Stations[0].Code != "le-bourget" || idx.Stations[0].Line != "L16/L17" {
		t.Errorf("Stations[0] = %+v, want le-bourget / L16/L17", idx.Stations[0])
	}
	if idx.Stations[1].Code != "nanterre-la-boule" || idx.Stations[1].Name != "Nanterre - La Boule" || idx.Stations[1].Line != "L15" {
		t.Errorf("Stations[1] = %+v, want nanterre-la-boule / Nanterre - La Boule / L15", idx.Stations[1])
	}
	// Too few stations fails validate's plausibility floor.
	if err := validate(bytes.NewReader(out.Bytes())); err == nil {
		t.Error("validate(2 stations) = nil error, want floor error")
	}
}
