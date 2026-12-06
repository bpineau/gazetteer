package communes

import "testing"

func TestDeptFromZip(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"75011": "75",
		"93100": "93",
		"20000": "2A", // Ajaccio
		"20200": "2B", // Bastia
		"97400": "974",
		"97133": "977", // Saint-Barthelemy
		"97150": "978", // Saint-Martin
		"98800": "988",
		"7501":  "",
		"7501x": "",
		"":      "",
	}
	for zip, want := range cases {
		if got := DeptFromZip(zip); got != want {
			t.Errorf("DeptFromZip(%q) = %q, want %q", zip, got, want)
		}
	}
}

func TestResolveINSEE(t *testing.T) {
	t.Parallel()
	table := MustDefault()

	cases := []struct {
		name, city, zip, want string
	}{
		{"paris_arrondissement", "Paris", "75011", "75111"},
		{"paris_16e_bis", "Paris", "75116", "75116"},
		{"lyon_arrondissement", "Lyon", "69003", "69383"},
		{"marseille_arrondissement", "Marseille", "13008", "13208"},
		{"plain_commune", "Montreuil", "93100", "93048"},
		{"city_dept_disambiguation", "Saint-Denis", "93200", "93066"},
		{"ligature_oe_ascii_input", "Salleboeuf", "33370", "33496"},
		{"ligature_oe_unicode_input", "Salleb\u0153uf", "33370", "33496"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := table.ResolveINSEE(c.city, c.zip)
			if !ok || got != c.want {
				t.Errorf("ResolveINSEE(%q, %q) = (%q, %v), want %q", c.city, c.zip, got, ok, c.want)
			}
		})
	}

	// PLM rules fire on zip alone, even with an empty city.
	if got, ok := table.ResolveINSEE("", "75005"); !ok || got != "75105" {
		t.Errorf("zip-only Paris = (%q, %v), want 75105", got, ok)
	}

	// Corsican retry: Bastia is 2B but a 201xx zip guesses 2A first.
	if got, ok := table.ResolveINSEE("Bastia", "20200"); !ok || got != "2B033" {
		t.Errorf("Bastia = (%q, %v), want 2B033", got, ok)
	}

	// Misses.
	if _, ok := table.ResolveINSEE("Nowhereville", "93100"); ok {
		t.Error("unknown city must miss")
	}
	if _, ok := table.ResolveINSEE("Paris", "750"); ok {
		t.Error("malformed zip must miss")
	}
	var nilTable *Table
	if _, ok := nilTable.ResolveINSEE("Montreuil", "93100"); ok {
		t.Error("nil table must miss for non-PLM zips")
	}
}

func TestResolveINSEEPostalRoutesAcrossDepartments(t *testing.T) {
	table := MustDefault()
	for _, tc := range []struct{ city, zip, want string }{
		{"Curbans", "05110", "04066"},
		{"Paray-Vieille-Poste", "94390", "91479"},
		{"Paris", "7500:", ""},
		{"Marseille", "1300:", ""},
	} {
		if got, ok := table.ResolveINSEE(tc.city, tc.zip); got != tc.want || ok != (tc.want != "") {
			t.Errorf("ResolveINSEE(%q, %q) = %q, %v; want %q", tc.city, tc.zip, got, ok, tc.want)
		}
	}
}

func TestNormalizeCityName_Ligatures(t *testing.T) {
	t.Parallel()
	table := MustDefault()
	depts := table.CityDepts("Oeuilly")
	if len(depts) != 2 || depts[0] != "02" || depts[1] != "51" {
		t.Errorf("CityDepts(\"Oeuilly\") = %v, want [02 51]", depts)
	}
	if got := normalizeCityName("Salleb\u0153uf"); got != "salleboeuf" {
		t.Errorf("normalizeCityName(Salleboeuf with oe) = %q, want salleboeuf", got)
	}
	if got := normalizeCityName("\u0152uilly"); got != "oeuilly" {
		t.Errorf("normalizeCityName(Oeuilly with OE) = %q, want oeuilly", got)
	}
	if got := normalizeCityName("C\u00e6n \u00c6"); got != "caenae" {
		t.Errorf("normalizeCityName(ae ligatures) = %q, want caenae", got)
	}
}
