package dvf

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

// TestBuiltLocalsChangeNoFilterResult pins the invariant the per-Query memo
// relies on: FilterMutations keeps and counts built-local rows only, so it
// returns the same comparables, in the same order, from builtLocals(in) as
// from in.
func TestBuiltLocalsChangeNoFilterResult(t *testing.T) {
	t.Parallel()
	var pools [][]Mutation
	for _, name := range []string{"dvfapi_mutations_75107_AD.json", "dvfapi_mutations_75110_AC.json", "dvfapi_mutations_77379_AB_commercial.json"} {
		var r MutationsResponse
		if err := json.Unmarshal(loadFixtureMutations(t, name), &r); err != nil {
			t.Fatal(err)
		}
		pools = append(pools, r.Data)
	}
	// Random pools mixing every type, shared mutation ids and parcels, and
	// rows without a parcel, so the cross-row rules (built-local count per
	// mutation, duplicate locals, cap per parcel) all fire.
	rng := rand.New(rand.NewPCG(1, 2))
	types := []string{"Appartement", "Maison", "Dépendance", "", "Local industriel. commercial ou assimilé"}
	for range 200 {
		pool := make([]Mutation, rng.IntN(60))
		for i := range pool {
			v, s := float64(50_000+rng.IntN(400_000)), float64(15+rng.IntN(120))
			pool[i] = Mutation{
				IDMutation:     []string{"", "2023-1", "2023-2", "2023-3"}[rng.IntN(4)],
				DateMutation:   []string{"2023-05-01", "2019-01-01", "bad"}[rng.IntN(3)],
				NatureMutation: []string{NatureMutationVente, "Echange"}[rng.IntN(2)],
				TypeLocal:      types[rng.IntN(len(types))],
				IDParcelle:     []string{"", "75107000AD0001", "75107000AD0002"}[rng.IntN(3)],
				ValeurFonciere: &v,
			}
			if rng.IntN(4) > 0 {
				pool[i].SurfaceReelleBati = &s
			}
		}
		pools = append(pools, pool)
	}
	window := WindowEndingAt(time.Date(2024, 12, 31, 0, 0, 0, 0, time.UTC))
	for i, pool := range pools {
		for _, target := range []string{"Appartement", "Maison"} {
			want := FilterMutations(pool, target, window)
			got := FilterMutations(builtLocals(pool), target, window)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("pool %d, %s: %d comparables from the built locals, %d from the pool", i, target, len(got), len(want))
			}
		}
	}
}
