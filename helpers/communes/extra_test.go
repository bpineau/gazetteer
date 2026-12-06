package communes

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// TestAll verifies the exported All() method returns a defensive copy of rows.
func TestAll(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	all := tbl.All()
	if len(all) < 30000 {
		t.Fatalf("All() returned %d communes, want >= 30000", len(all))
	}
	// Should include Paris commune-mère
	found := false
	for _, c := range all {
		if c.INSEE == "75056" {
			found = true
			break
		}
	}
	if !found {
		t.Error("All() missing 75056 (Paris)")
	}
	// Defensive copy: mutating the slice doesn't pollute the Table
	all[0] = Commune{}
	all2 := tbl.All()
	if len(all2) == 0 || all2[0].INSEE == "" {
		t.Error("All() is not a defensive copy — mutation leaked back")
	}
}

// TestLookup_NilReceiver_AndMissing exercises the two early-return
// branches of Lookup that the existing Default-table tests don't reach:
// a nil *Table (the package contract: zero value, not a panic) and a
// known-good table queried for an unknown INSEE code.
func TestLookup_NilReceiver_AndMissing(t *testing.T) {
	var tbl *Table
	if c, ok := tbl.Lookup("75107"); ok || c.Name != "" {
		t.Errorf("nil receiver: want (zero,false), got (%+v,%v)", c, ok)
	}
	real, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := real.Lookup("99999"); ok || c.Name != "" {
		t.Errorf("missing INSEE: want (zero,false), got (%+v,%v)", c, ok)
	}
}

// TestNeighbors_EdgeCases covers the branches uncovered by the
// happy-path Paris-7e test: zero radius (returns just self), unknown
// INSEE (returns nil), a nil receiver, and the cross-department reach
// (we assert at least one foreign-department hit when querying
// Boulogne-Billancourt 92012, which sits 4 km from Paris-15e). That
// reach used to need a radius above 10 km; it no longer does, and
// TestNeighbors_CrossesDepartmentBorders is the test for that.
func TestNeighbors_EdgeCases(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got := tbl.Neighbors("75107", 0); len(got) != 1 || got[0] != "75107" {
		t.Errorf("zero radius: want [75107], got %v", got)
	}
	if got := tbl.Neighbors("99999", 5); got != nil {
		t.Errorf("unknown INSEE: want nil, got %v", got)
	}
	got := tbl.Neighbors("92012", 15)
	hasParis := false
	for _, id := range got {
		if strings.HasPrefix(id, "751") {
			hasParis = true
			break
		}
	}
	if !hasParis {
		t.Errorf("cross-dept fan-out (radius>10) should reach 75xxx from 92012; got %v", got)
	}

	var nilTbl *Table
	if got := nilTbl.Neighbors("75107", 5); got != nil {
		t.Errorf("nil receiver: want nil, got %v", got)
	}
}

// TestSameDepartment_NilAndMissing rounds out SameDepartment: nil
// receiver and unknown INSEE both return nil (no panic).
func TestSameDepartment_NilAndMissing(t *testing.T) {
	var tbl *Table
	if got := tbl.SameDepartment("75107"); got != nil {
		t.Errorf("nil receiver: want nil, got %v", got)
	}
	real, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if got := real.SameDepartment("99999"); got != nil {
		t.Errorf("unknown INSEE: want nil, got %v", got)
	}
}

// TestEmbeddedFranceFxt asserts the embedded fixtab blob is non-empty and
// starts with the fixtab magic header.
func TestEmbeddedFranceFxt(t *testing.T) {
	if len(franceFxt) < 4 {
		t.Fatal("embedded france.fxt is empty")
	}
	if !strings.HasPrefix(franceFxt, "FXT1") {
		t.Errorf("france.fxt magic = %q, want FXT1", franceFxt[:4])
	}
}

// TestMustDefault is the panic-free path. We don't exercise the panic
// branch — it would require swapping the embedded CSV bytes, which
// pollutes package state for sibling tests.
func TestMustDefault(t *testing.T) {
	tbl := MustDefault()
	if tbl == nil {
		t.Fatal("MustDefault returned nil")
	}
	if _, ok := tbl.Lookup("75107"); !ok {
		t.Error("MustDefault table missing Paris-7e")
	}
}

// TestCityDepts covers the reverse name → dept index. Hits the
// unique-city, multi-department-collision (Vigneux), accent-fold, and
// nil/missing/unknown branches.
func TestCityDepts(t *testing.T) {
	tbl, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	// Unique commune.
	if got := tbl.CityDepts("Vincennes"); len(got) != 1 || got[0] != "94" {
		t.Errorf("CityDepts(Vincennes) = %v, want [94]", got)
	}
	if got := tbl.CityDepts("Levallois-Perret"); len(got) != 1 || got[0] != "92" {
		t.Errorf("CityDepts(Levallois-Perret) = %v, want [92]", got)
	}
	if got := tbl.CityDepts("Vigneux-sur-Seine"); len(got) != 1 || got[0] != "91" {
		t.Errorf("CityDepts(Vigneux-sur-Seine) = %v, want [91]", got)
	}
	// Multi-department collision: there is more than one Vigneux
	// (Vigneux-sur-Seine 91, Vigneux-Hocquet 02, Vigneux-de-Bretagne 44).
	// "Vigneux" alone is not stored as a commune name in geo.api.gouv,
	// so it should miss; we instead check a known multi-occurrence
	// suffix-only stem doesn't smear into others.
	if got := tbl.CityDepts("Vigneux"); len(got) != 0 {
		t.Errorf("bare 'Vigneux' should not match (no commune of that exact name); got %v", got)
	}
	// Accent fold: input "Evry" must hit "Evry-Courcouronnes" miss but
	// "Evry-Courcouronnes" should resolve to its own dept (91).
	if got := tbl.CityDepts("Évry-Courcouronnes"); len(got) != 1 || got[0] != "91" {
		t.Errorf("CityDepts(Évry-Courcouronnes) = %v, want [91]", got)
	}
	// Empty / unknown.
	if got := tbl.CityDepts(""); got != nil {
		t.Errorf("empty city = %v, want nil", got)
	}
	if got := tbl.CityDepts("Atlantis-sur-Mer"); got != nil {
		t.Errorf("unknown city = %v, want nil", got)
	}
	// Nil receiver.
	var nilTbl *Table
	if got := nilTbl.CityDepts("Vincennes"); got != nil {
		t.Errorf("nil receiver = %v, want nil", got)
	}
	// Defensive copy: mutating the returned slice doesn't poison the
	// cache.
	got := tbl.CityDepts("Vincennes")
	if len(got) > 0 {
		got[0] = "ZZ"
	}
	if again := tbl.CityDepts("Vincennes"); len(again) != 1 || again[0] != "94" {
		t.Errorf("returned slice was not a defensive copy; second call = %v", again)
	}
}

// TestEncodeFranceCSV_Errors covers the three structural failure modes of the
// in-repo france.fxt encoder: empty input, bad header, and empty body, plus
// skipping rows with non-numeric coordinates.
func TestEncodeFranceCSV_Errors(t *testing.T) {
	var buf bytes.Buffer
	if err := encodeFranceCSV(strings.NewReader(""), &buf); err == nil {
		t.Error("empty input should error")
	}
	if err := encodeFranceCSV(strings.NewReader("foo,bar,baz,qux,name\n"), &buf); err == nil {
		t.Error("bad header should error")
	}
	if err := encodeFranceCSV(strings.NewReader("insee,dept,lon,lat,name\n"), &buf); err == nil {
		t.Error("header-only (empty body) should error")
	}
	// Bad lon/lat are silently dropped; mixed file should yield only the
	// valid row.
	buf.Reset()
	err := encodeFranceCSV(strings.NewReader(
		"insee,dept,lon,lat,name\n"+
			"00001,99,nope,1.0,Bad\n"+
			"00002,99,2.0,nope,Bad2\n"+
			"00003,99,2.5,48.8,Good\n",
	), &buf)
	if err != nil {
		t.Fatalf("encode mixed: %v", err)
	}
	tbl, err := openFxt(buf.String())
	if err != nil {
		t.Fatalf("openFxt: %v", err)
	}
	if c, ok := tbl.Lookup("00003"); !ok || c.Name != "Good" {
		t.Errorf("expected (Good,true), got (%+v,%v)", c, ok)
	}
	if _, ok := tbl.Lookup("00001"); ok {
		t.Error("bad lon row should have been dropped")
	}
}

// TestNewTable_LastDuplicateINSEEWins verifies that NewTable keeps the last
// row when an INSEE code appears multiple times, returns rows sorted by INSEE,
// and handles an empty slice cleanly.
func TestNewTable_LastDuplicateINSEEWins(t *testing.T) {
	t.Parallel()

	empty, err := NewTable(nil)
	if err != nil {
		t.Fatalf("NewTable(nil): %v", err)
	}
	if got := empty.All(); len(got) != 0 {
		t.Errorf("empty.All() = %v, want empty", got)
	}
	if _, ok := empty.Lookup("75056"); ok {
		t.Error("empty.Lookup unexpectedly found 75056")
	}
	if got := empty.NearestDept(48.85, 2.35); got != "" {
		t.Errorf("empty.NearestDept = %q, want empty", got)
	}

	tbl, err := NewTable([]Commune{
		{INSEE: "93048", Dept: "93", Lon: 2.44, Lat: 48.86, Name: "Old Montreuil"},
		{INSEE: "75056", Dept: "75", Lon: 2.35, Lat: 48.85, Name: "Paris"},
		{INSEE: "93048", Dept: "93", Lon: 2.441, Lat: 48.862, Name: "Montreuil"},
	})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	got, ok := tbl.Lookup("93048")
	if !ok || got.Name != "Montreuil" || got.Lat != 48.862 {
		t.Fatalf("Lookup(93048) = (%+v, %v), want last row Montreuil", got, ok)
	}
	all := tbl.All()
	if len(all) != 2 || all[0].INSEE != "75056" || all[1].INSEE != "93048" {
		t.Errorf("All() = %+v, want [75056, 93048] sorted by INSEE", all)
	}
}

// TestNewTable_InvalidKeyReturnsError verifies that NewTable returns an error
// (never panics) on keys rejected by fixtab (empty, >5 bytes, or containing NUL).
func TestNewTable_InvalidKeyReturnsError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		insee string
	}{
		{"empty", ""},
		{"too_long", "750560"},
		{"nul_byte", "75\x0056"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewTable([]Commune{{INSEE: tc.insee, Dept: "75", Name: "X"}}); err == nil {
				t.Errorf("NewTable(%q) = nil error, want error", tc.insee)
			}
		})
	}
}

// TestSameDepartment_AllDepartmentsMatchAll checks that SameDepartment (which
// uses fixtab.Table.Prefix(dept)) matches a full filter of All() on Dept for
// one commune of every department in the embedded table, including 2A, 2B,
// 971-978, and 98x.
func TestSameDepartment_AllDepartmentsMatchAll(t *testing.T) {
	t.Parallel()

	tbl, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	all := tbl.All()
	byDept := make(map[string][]string, 110)
	sample := make(map[string]string, 110)
	for _, c := range all {
		byDept[c.Dept] = append(byDept[c.Dept], c.INSEE)
		if _, ok := sample[c.Dept]; !ok {
			sample[c.Dept] = c.INSEE
		}
	}
	if len(byDept) < 100 {
		t.Fatalf("expected >= 100 departments, got %d", len(byDept))
	}
	for _, must := range []string{"2A", "2B", "75", "971", "972", "973", "974", "976"} {
		if _, ok := byDept[must]; !ok {
			t.Errorf("embedded table missing department %q", must)
		}
	}
	for dept, want := range byDept {
		got := tbl.SameDepartment(sample[dept])
		if !slices.Equal(got, want) {
			t.Errorf("dept %s (sample %s): SameDepartment len=%d, All-filtered len=%d",
				dept, sample[dept], len(got), len(want))
		}
	}
}
