package iris

import (
	"context"
	"testing"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/sources/filoiris"
	"github.com/bpineau/gazetteer/sources/logiris"
)

// knownLogirisMissingH lists the habitat (typ == "H") IRISes in iris.fxt that
// are legitimately absent from logiris.fxt:
//   - 770670104..770670107: Cesson redrew 3 IRISes into 4 (non-1:1 split/merge;
//     no crosswalk is valid until INSEE RP publishes on the new découpage).
//   - 930010301 (Aubervilliers Gendarmerie), 950180601 (Argenteuil
//     Chateaubriand): no private residential stock in INSEE RP.
var knownLogirisMissingH = map[string]bool{
	"770670104": true,
	"770670105": true,
	"770670106": true,
	"770670107": true,
	"930010301": true,
	"950180601": true,
}

// knownFiloirisMissingH lists the 150 habitat (typ == "H") IRISes in iris.fxt
// legitimately absent from filoiris.fxt (4 Cesson redrawn IRISes + 146 IRISes
// suppressed by INSEE Filosofi statistical secrecy). Any future commune merger
// introducing unmapped habitat codes will fail TestHabitatIRISCoverage.
var knownFiloirisMissingH = map[string]bool{
	"751010101": true, "751041602": true, "751072603": true, "751082901": true, "751124622": true,
	"751135017": true, "751145401": true, "751187027": true, "751197407": true, "770140104": true,
	"770140105": true, "770670104": true, "770670105": true, "770670106": true, "770670107": true,
	"771520303": true, "772840402": true, "772840403": true, "772840502": true, "772840602": true,
	"772880102": true, "772880204": true, "773050102": true, "773050103": true, "773500303": true,
	"773500401": true, "773900202": true, "780150101": true, "780290104": true, "780290105": true,
	"780290106": true, "781260108": true, "781380105": true, "781580101": true, "781580102": true,
	"781580104": true, "781580105": true, "781580112": true, "781580113": true, "782420101": true,
	"782420102": true, "783220103": true, "783610102": true, "783610105": true, "783610106": true,
	"783610107": true, "783610108": true, "783610109": true, "784010102": true, "784400105": true,
	"784400109": true, "784400110": true, "785860801": true, "911610104": true, "911740102": true,
	"911740702": true, "912860103": true, "912860104": true, "912860105": true, "912860106": true,
	"912860108": true, "912860109": true, "914210106": true, "915210111": true, "915700104": true,
	"915700105": true, "915700106": true, "916870110": true, "920040304": true, "920040503": true,
	"920090104": true, "920090106": true, "920230501": true, "920240201": true, "920240302": true,
	"920250105": true, "920360103": true, "920360401": true, "920360404": true, "920440119": true,
	"920480103": true, "920480105": true, "920480107": true, "920500101": true, "920500205": true,
	"920500403": true, "920500408": true, "920500607": true, "920500701": true, "920620102": true,
	"920630704": true, "920630705": true, "920730105": true, "920730106": true, "920730109": true,
	"920730110": true, "920730115": true, "920780101": true, "930010301": true, "930050208": true,
	"930050701": true, "930050802": true, "930050804": true, "930070102": true, "930070109": true,
	"930080103": true, "930080108": true, "930080109": true, "930100102": true, "930140102": true,
	"930140105": true, "930140111": true, "930310405": true, "930470102": true, "930470103": true,
	"930500106": true, "930500107": true, "930510303": true, "930640107": true, "930660702": true,
	"930660705": true, "930710102": true, "930720103": true, "930780115": true, "940171203": true,
	"940280401": true, "940340112": true, "940410109": true, "940540102": true, "950180303": true,
	"950180601": true, "950180602": true, "950630101": true, "951270101": true, "951270121": true,
	"951270123": true, "951270125": true, "952680104": true, "952680105": true, "952680106": true,
	"952680107": true, "952770301": true, "952770501": true, "954870102": true, "955850108": true,
	"955850112": true, "955850121": true, "955850122": true, "956370106": true, "956800114": true,
}

// TestHabitatIRISCoverage guards against silent coverage regressions when
// iris.fxt refreshes ahead of logiris.fxt / filoiris.fxt (e.g. a commune
// merger renaming IRIS codes). Every habitat (typ == "H") IRIS in iris.fxt
// must resolve in logiris and filoiris (directly or via the 1-to-1 crosswalk),
// except the explicit allowlists above.
func TestHabitatIRISCoverage(t *testing.T) {
	t.Parallel()

	irisIdx, err := Load("")
	if err != nil {
		t.Fatalf("iris.Load: %v", err)
	}
	logIdx, err := logiris.Load("")
	if err != nil {
		t.Fatalf("logiris.Load: %v", err)
	}
	filoIdx, err := filoiris.Load("")
	if err != nil {
		t.Fatalf("filoiris.Load: %v", err)
	}

	habitatCount := 0
	for code, c := range irisIdx.cells.All() {
		if c.Typ != "H" {
			continue
		}
		habitatCount++
		if _, ok := logIdx.Lookup(code); !ok {
			if !knownLogirisMissingH[code] {
				t.Errorf("habitat IRIS %s (%s) missing from logiris (unmapped commune merger?)", code, c.Nom)
			}
		} else if knownLogirisMissingH[code] {
			t.Errorf("habitat IRIS %s (%s) now resolves in logiris - remove from knownLogirisMissingH", code, c.Nom)
		}
		if _, ok := filoIdx.Lookup(code); !ok {
			if !knownFiloirisMissingH[code] {
				t.Errorf("habitat IRIS %s (%s) missing from filoiris (unmapped commune merger?)", code, c.Nom)
			}
		} else if knownFiloirisMissingH[code] {
			t.Errorf("habitat IRIS %s (%s) now resolves in filoiris - remove from knownFiloirisMissingH", code, c.Nom)
		}
	}
	if habitatCount < 4000 {
		t.Fatalf("expected >= 4000 habitat IRISes in iris.fxt, got %d", habitatCount)
	}

	// End-to-end check on Pierrefitte-sur-Seine Centre Ville (merged into
	// Saint-Denis as 930661605): iris resolves 930661605, and both logiris and
	// filoiris answer via the 1-to-1 crosswalk to 930590105.
	ctx := context.Background()
	ir, err := Query(ctx, Options{}, gazetteer.Listing{Lat: new(48.9647), Lon: new(2.3607)})
	if err != nil {
		t.Fatalf("iris.Query Pierrefitte: %v", err)
	}
	if ir.CodeIRIS != "930661605" {
		t.Fatalf("Pierrefitte IRIS = %q, want 930661605", ir.CodeIRIS)
	}
	lr, err := logiris.Query(ctx, logiris.Options{}, gazetteer.Listing{IRIS: ir.CodeIRIS})
	if err != nil || lr.IsEmpty() {
		t.Fatalf("logiris.Query(%s) = (%+v, %v), want populated", ir.CodeIRIS, lr, err)
	}
	fr, err := filoiris.Query(ctx, filoiris.Options{}, gazetteer.Listing{IRIS: ir.CodeIRIS})
	if err != nil || fr.IsEmpty() {
		t.Fatalf("filoiris.Query(%s) = (%+v, %v), want populated", ir.CodeIRIS, fr, err)
	}
}
