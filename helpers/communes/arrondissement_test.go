package communes

import "testing"

func TestFoldArrondissement(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want string
	}{
		// Paris
		{"75056", "75056"}, // parent passthrough
		{"75101", "75056"},
		{"75116", "75056"},
		{"75120", "75056"},
		// Lyon
		{"69123", "69123"}, // parent passthrough
		{"69381", "69123"},
		{"69389", "69123"},
		// Marseille
		{"13055", "13055"}, // parent passthrough
		{"13201", "13055"},
		{"13216", "13055"},
		// Other (no fold)
		{"33063", "33063"}, // Bordeaux
		{"59350", "59350"}, // Lille
		// Pathological
		{"", ""},
		{"7510", "7510"},     // 4-digit, untouched
		{"751011", "751011"}, // 6-digit, untouched
		// 752xx (Paris postcode prefix but NOT arrondissement INSEE) — untouched
		{"75200", "75200"},
	}
	for _, c := range cases {
		if got := FoldArrondissement(c.in); got != c.want {
			t.Errorf("FoldArrondissement(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestArrondissementParents(t *testing.T) {
	m := ArrondissementParents()
	if len(m) != 45 {
		t.Fatalf("len = %d, want 45 (20 Paris + 9 Lyon + 16 Marseille)", len(m))
	}
	for alias, parent := range m {
		// The enumerable map and the query-time fold must agree.
		if got := FoldArrondissement(alias); got != parent {
			t.Errorf("FoldArrondissement(%s) = %s, want %s", alias, got, parent)
		}
	}
	for _, probe := range []struct{ alias, parent string }{
		{"75101", "75056"}, {"75120", "75056"},
		{"69381", "69123"}, {"69389", "69123"},
		{"13201", "13055"}, {"13216", "13055"},
	} {
		if m[probe.alias] != probe.parent {
			t.Errorf("m[%s] = %s, want %s", probe.alias, m[probe.alias], probe.parent)
		}
	}
}

func TestResolveArrondissement(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		insee     string
		zip       string
		wantINSEE string
		wantOK    bool
	}{
		// Paris parent + matching zip
		{"paris_1er", "75056", "75001", "75101", true},
		{"paris_11e", "75056", "75011", "75111", true},
		{"paris_16e_bis", "75056", "75116", "75116", true},
		{"paris_20e", "75056", "75020", "75120", true},
		{"paris_whitespace", " 75056 ", " 75005 ", "75105", true},
		// Paris parent misses
		{"paris_bare", "75056", "", "", false},
		{"paris_75000", "75056", "75000", "", false},
		{"paris_75021", "75056", "75021", "", false},
		{"paris_wrong_city_lyon_zip", "75056", "69003", "", false},
		{"paris_malformed_zip", "75056", "7500:", "", false},
		// Lyon parent
		{"lyon_1er", "69123", "69001", "69381", true},
		{"lyon_9e", "69123", "69009", "69389", true},
		{"lyon_bare", "69123", "", "", false},
		{"lyon_69000", "69123", "69000", "", false},
		{"lyon_villeurbanne_zip", "69123", "69100", "", false},
		{"lyon_wrong_city_paris_zip", "69123", "75011", "", false},
		// Marseille parent
		{"marseille_1er", "13055", "13001", "13201", true},
		{"marseille_16e", "13055", "13016", "13216", true},
		{"marseille_bare", "13055", "", "", false},
		{"marseille_13000", "13055", "13000", "", false},
		{"marseille_13017", "13055", "13017", "", false},
		{"marseille_wrong_city_zip", "13055", "75011", "", false},
		// Non-parent codes pass through unchanged
		{"arrondissement_passthrough", "75111", "", "75111", true},
		{"lyon_arr_passthrough", "69383", "", "69383", true},
		{"marseille_arr_passthrough", "13208", "", "13208", true},
		{"plain_commune_passthrough", "93048", "93100", "93048", true},
		{"empty_passthrough", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ResolveArrondissement(tc.insee, tc.zip)
			if got != tc.wantINSEE || ok != tc.wantOK {
				t.Errorf("ResolveArrondissement(%q, %q) = (%q, %v), want (%q, %v)",
					tc.insee, tc.zip, got, ok, tc.wantINSEE, tc.wantOK)
			}
		})
	}
}
