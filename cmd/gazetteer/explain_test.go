package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/banx"
)

func TestMissingInputs(t *testing.T) {
	t.Parallel()
	withIRIS := gazetteer.Listing{IRIS: "751103806"}
	withINSEE := gazetteer.Listing{INSEE: "75110", Address: "x"}
	cases := []struct {
		name   string
		inputs []inputClause
		l      gazetteer.Listing
		want   []string
	}{
		{"iris missing", []inputClause{need("Listing.IRIS")}, gazetteer.Listing{}, []string{"Listing.IRIS"}},
		{"iris present", []inputClause{need("Listing.IRIS")}, withIRIS, nil},
		{"INSEE-or-address satisfied by INSEE", []inputClause{need("INSEE", "address")}, withINSEE, nil},
		{"rooms missing", []inputClause{need("INSEE"), need("rooms")}, withINSEE, []string{"rooms"}},
		{"all present", []inputClause{need("lat/lon")}, gazetteer.Listing{Lat: new(48.8), Lon: new(2.3)}, nil},
		{"optional clause never gates", []inputClause{need("INSEE"), optional("for €-total", "surface")}, withINSEE, nil},
		{"zip satisfies zip-or-INSEE", []inputClause{need("zip", "INSEE")}, gazetteer.Listing{Zip: "93100"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := missingInputs(c.inputs, c.l)
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("missingInputs = %v, want %v", got, c.want)
			}
		})
	}
}

func TestEmptyVerdict(t *testing.T) {
	t.Parallel()

	// filoiris needs Listing.IRIS; a Listing without it → "missing" verdict.
	v := emptyVerdict("filoiris", gazetteer.Listing{INSEE: "13001"})
	if !strings.Contains(v, "missing Listing.IRIS") {
		t.Errorf("filoiris verdict = %q, want a missing-Listing.IRIS cause", v)
	}

	// oll needs INSEE + rooms; with both present the cause is coverage/no-data,
	// and the verdict surfaces oll's Paris exclusion.
	v = emptyVerdict("oll", gazetteer.Listing{INSEE: "75110", Rooms: new(2)})
	if !strings.Contains(v, "no data for this address") || !strings.Contains(v, "Paris") {
		t.Errorf("oll verdict = %q, want a coverage/no-data cause mentioning Paris", v)
	}
}

func TestEmptyVerdict_CoarseCoordPrecision(t *testing.T) {
	t.Parallel()
	lat, lon := 48.8627, 2.4436

	// rnc requires housenumber for geo matching; a street-precision match must
	// surface the precision mismatch rather than "inputs present -> no data".
	v := emptyVerdict("rnc", gazetteer.Listing{
		INSEE: "93048", Lat: &lat, Lon: &lon, CoordPrecision: banx.PrecisionStreet,
	})
	if !strings.Contains(v, "street") || !strings.Contains(v, "housenumber") {
		t.Errorf("rnc coarse verdict = %q, want mention of street and housenumber", v)
	}

	// osm_transit requires street precision; municipality precision must explain it.
	v = emptyVerdict("osm_transit", gazetteer.Listing{
		INSEE: "93048", Lat: &lat, Lon: &lon, CoordPrecision: banx.PrecisionMunicipality,
	})
	if !strings.Contains(v, "municipality") || !strings.Contains(v, "street") {
		t.Errorf("osm_transit coarse verdict = %q, want mention of municipality and street", v)
	}

	// filoiris missing IRIS when CoordPrecision is municipality should explain
	// both the missing IRIS and why the normalizer did not resolve one.
	v = emptyVerdict("filoiris", gazetteer.Listing{
		INSEE: "93048", Lat: &lat, Lon: &lon, CoordPrecision: banx.PrecisionMunicipality,
	})
	if !strings.Contains(v, "Listing.IRIS") || !strings.Contains(v, "municipality") {
		t.Errorf("filoiris coarse verdict = %q, want mention of Listing.IRIS and municipality", v)
	}
}

func TestPrintDiagnosis_SeparatesSkippedAndFailed(t *testing.T) {
	t.Parallel()
	lat, lon := 48.8627, 2.4436
	d := gazetteer.Dossier{
		Listing: gazetteer.Listing{
			Address:        "12 rue de Paris, 93100 Montreuil",
			INSEE:          "93048",
			Lat:            &lat,
			Lon:            &lon,
			CoordPrecision: banx.PrecisionStreet,
			GeocodeScore:   0.81,
		},
		Results: map[string]gazetteer.Result{
			"dvf":         {Name: "dvf", Status: gazetteer.StatusOK, Data: &filledResult{}},
			"oll":         {Name: "oll", Status: gazetteer.StatusOKEmpty, Data: &emptyResult{}},
			"encadrement": {Name: "encadrement", Status: gazetteer.StatusSkippedPrereq, Err: gazetteer.ErrUnsupportedPropertyType},
			"georisques":  {Name: "georisques", Status: gazetteer.StatusFailedTransient, Err: errors.New("upstream 503")},
		},
	}
	var buf bytes.Buffer
	printDiagnosis(&buf, d)
	out := buf.String()
	for _, want := range []string{
		"coord_precision:",
		"street",
		"geocode_score:",
		"0.81",
		"1 source(s) returned data, 1 empty, 1 skipped, 1 failed.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("printDiagnosis missing %q:\n%s", want, out)
		}
	}
}

func TestIsOKWithData(t *testing.T) {
	t.Parallel()
	if !isOKWithData(gazetteer.Result{Status: gazetteer.StatusOK, Data: &filledResult{}}) {
		t.Error("OK + non-empty should be data")
	}
	if isOKWithData(gazetteer.Result{Status: gazetteer.StatusOKEmpty, Data: &emptyResult{}}) {
		t.Error("OKEmpty should not be data")
	}
}

// tiny EmptyReporter doubles for isOKWithData.
type filledResult struct{}

func (filledResult) IsEmpty() bool { return false }

type emptyResult struct{}

func (emptyResult) IsEmpty() bool { return true }
