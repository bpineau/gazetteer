package dvfagg

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bpineau/gazetteer/gazetteer"
)

func TestSource_Basics(t *testing.T) {
	s := NewSource(Options{})
	if s.Name() != Name || s.Version() != Version {
		t.Fatalf("identity mismatch: %q v%d", s.Name(), s.Version())
	}
	sets := s.Datasets()
	if len(sets) != 1 || sets[0].Source != Name || sets[0].Processed.Name != embedName {
		t.Fatalf("Datasets() wrong: %+v", sets)
	}
}

func TestSource_QueryKnownCommune(t *testing.T) {
	s := NewSource(Options{})
	got, err := s.Query(context.Background(), gazetteer.Listing{INSEE: "95268"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	r, ok := got.(*Result)
	// Embedded data is the live national artifact (refreshed ~2×/year), so
	// assert shape, not an exact value (exact-value coverage is in the
	// injected-Index test). Garges (95268) is a populated 95 commune.
	if !ok || r.IsEmpty() || r.PriceMedianSmallEURM2 <= 0 || r.N <= 0 || r.Dept != "95" {
		t.Fatalf("bad query result: %#v (ok=%v)", got, ok)
	}
}

func mustNewIndex(t *testing.T, byINSEE map[string]Result) *Index {
	t.Helper()
	idx, err := newIndex(byINSEE)
	if err != nil {
		t.Fatalf("newIndex: %v", err)
	}
	return idx
}

func TestSource_QueryWithInjectedIndex(t *testing.T) {
	idx := mustNewIndex(t, map[string]Result{
		"99999": {N: 7, PriceMedianSmallEURM2: 1234, Dept: "99"},
	})
	s := NewSource(Options{Index: idx})
	got, err := s.Query(context.Background(), gazetteer.Listing{INSEE: "99999"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	r, ok := got.(*Result)
	if !ok {
		t.Fatalf("want *Result, got %T", got)
	}
	if r.PriceMedianSmallEURM2 != 1234 {
		t.Fatalf("want PriceMedianSmallEURM2=1234, got %v", r.PriceMedianSmallEURM2)
	}
	if r.Evidence.INSEE != "99999" {
		t.Fatalf("want Evidence.INSEE=99999, got %q", r.Evidence.INSEE)
	}
}

// A missing INSEE must surface as ErrInsufficientInputs (uniform contract),
// not a silent empty Result.
func TestSource_MissingINSEE(t *testing.T) {
	s := NewSource(Options{Index: mustNewIndex(t, nil)})
	if _, err := s.Query(context.Background(), gazetteer.Listing{}); !errors.Is(err, gazetteer.ErrInsufficientInputs) {
		t.Fatalf("want ErrInsufficientInputs for blank INSEE, got %v", err)
	}
}

func TestNewIndex_InvalidKeyReturnsError(t *testing.T) {
	t.Parallel()
	if _, err := newIndex(map[string]Result{"750560": {N: 1}}); err == nil {
		t.Error("newIndex(6-byte key) = nil error, want error")
	}
	if _, err := newIndex(map[string]Result{"": {N: 1}}); err == nil {
		t.Error("newIndex(empty key) = nil error, want error")
	}
}

// The atomic Query helper mirrors the other sources' contract.
func TestQuery_AtomicHelper(t *testing.T) {
	idx := mustNewIndex(t, map[string]Result{"95268": {N: 9, PriceMedianEURM2: 4200, Dept: "95"}})
	r, err := Query(context.Background(), Options{Index: idx}, gazetteer.Listing{INSEE: "95268"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if r.IsEmpty() || r.PriceMedianEURM2 != 4200 || r.Evidence.INSEE != "95268" {
		t.Fatalf("unexpected Result: %+v (evidence %+v)", r, r.Evidence)
	}
}

// TestQuery_ArrondissementParentIsRefused pins the loud failure: geo-dvf ships
// no row for 75056 / 69123 / 13055, and answering "no qualifying sale" for
// Paris, Lyon or Marseille would be believed. communes.ResolveINSEE("Paris",
// "75000") hands a caller exactly one of these codes.
func TestQuery_ArrondissementParentIsRefused(t *testing.T) {
	t.Parallel()
	for _, insee := range []string{"75056", "69123", "13055"} {
		_, err := Query(context.Background(), Options{}, gazetteer.Listing{INSEE: insee})
		if !errors.Is(err, gazetteer.ErrInsufficientInputs) {
			t.Errorf("Query(%s) err = %v, want ErrInsufficientInputs", insee, err)
		}
	}
	// The arrondissement itself answers normally.
	res, err := Query(context.Background(), Options{}, gazetteer.Listing{INSEE: "75101"})
	if err != nil {
		t.Fatalf("Query(75101): %v", err)
	}
	if res.IsEmpty() || res.PriceMedianEURM2 <= 0 {
		t.Errorf("Query(75101) = %+v, want a populated Paris 1er aggregate", res)
	}
}

// TestQuery_ArrondissementParentWithZip pins that Paris/Lyon/Marseille parent
// commune codes resolve to the matching arrondissement when Listing.Zip carries
// a valid arrondissement postal code of the same city, and still fail when the
// zip is from another city.
func TestQuery_ArrondissementParentWithZip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		parent, zip, wantINSEE string
	}{
		{"75056", "75011", "75111"},
		{"75056", "75116", "75116"},
		{"69123", "69003", "69383"},
		{"13055", "13008", "13208"},
	} {
		t.Run(tc.parent+"_"+tc.zip, func(t *testing.T) {
			res, err := Query(context.Background(), Options{}, gazetteer.Listing{
				INSEE: tc.parent,
				Zip:   tc.zip,
			})
			if err != nil {
				t.Fatalf("Query(%s, %s): %v", tc.parent, tc.zip, err)
			}
			if res.IsEmpty() || res.PriceMedianEURM2 <= 0 {
				t.Errorf("Query(%s, %s) = %+v, want populated aggregate", tc.parent, tc.zip, res)
			}
			if res.Evidence.INSEE != tc.wantINSEE {
				t.Errorf("Evidence.INSEE = %q, want %q", res.Evidence.INSEE, tc.wantINSEE)
			}
		})
	}
	if _, err := Query(context.Background(), Options{}, gazetteer.Listing{INSEE: "75056", Zip: "69003"}); !errors.Is(err, gazetteer.ErrInsufficientInputs) {
		t.Errorf("mismatched parent+zip err = %v, want ErrInsufficientInputs", err)
	}
}

// TestQuery_AsOfBeforeTheDataIsEmpty pins that a valuation dated before the
// aggregate's last month gets no reading (the aggregate cannot be cut at a
// date), while a later or unset date reads the aggregate and its coverage.
func TestQuery_AsOfBeforeTheDataIsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := func(asOf time.Time) *Result {
		t.Helper()
		r, err := Query(ctx, Options{}, gazetteer.Listing{INSEE: "75101", AsOf: asOf})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	now := at(time.Time{})
	if now.IsEmpty() || now.DataThrough == "" {
		t.Fatalf("unset AsOf: empty %v, through %q; want the aggregate and its coverage", now.IsEmpty(), now.DataThrough)
	}
	end, _ := monthEnd(now.DataThrough)
	if r := at(end.AddDate(0, 0, -1)); !r.IsEmpty() || r.Evidence.Note == "" {
		t.Errorf("AsOf inside the data window: empty %v note %q, want empty with a note", r.IsEmpty(), r.Evidence.Note)
	}
	if r := at(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); !r.IsEmpty() {
		t.Errorf("AsOf 2000-01-01: got %v EUR/m2 from later sales", r.PriceMedianEURM2)
	}
	if r := at(end); r.IsEmpty() {
		t.Error("AsOf at the data's end: empty, want the aggregate")
	}
}
