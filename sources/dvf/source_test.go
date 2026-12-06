package dvf

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/banx"
	"github.com/bpineau/gazetteer/helpers/circuit"
	"github.com/bpineau/gazetteer/helpers/geopoly"
	"github.com/bpineau/gazetteer/helpers/httpx"
	"github.com/bpineau/gazetteer/helpers/kvcache/memcache"
)

// stubGeocoder returns a fixed result. Used by tests that don't care
// about geocoding mechanics.
type stubGeocoder struct {
	res banx.GeocodeResult
	err error
}

func (s stubGeocoder) Geocode(_ context.Context, _ banx.GeocodeQuery) (banx.GeocodeResult, error) {
	if s.err != nil {
		return banx.GeocodeResult{}, s.err
	}
	return s.res, nil
}

// loadFixtureMutations reads the DVF API envelope from testdata.
func loadFixtureMutations(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// withBaseURL swaps APIBaseURL for the duration of a test.
func withBaseURL(t *testing.T, u string) {
	t.Helper()
	prev := APIBaseURL
	APIBaseURL = u
	t.Cleanup(func() { APIBaseURL = prev })
}

// newHTTPClient builds an httpx client suitable for tests (no retries
// so failures surface fast).
func newHTTPClient(t *testing.T) *httpx.Client {
	t.Helper()
	c, err := httpx.New(httpx.Options{})
	if err != nil {
		t.Fatalf("httpx.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// mustNewSource is a historical test-only alias of NewSource, kept so
// the many call sites below read unchanged now that NewSource is
// infallible.
func mustNewSource(t *testing.T, opts Options) *Source {
	t.Helper()
	return NewSource(opts)
}

func TestSource_NameVersion(t *testing.T) {
	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{HTTP: hc, Geocoder: stubGeocoder{}})
	if s.Name() != Name {
		t.Errorf("Name() = %q, want %q", s.Name(), Name)
	}
	if s.Version() != sourceVersion {
		t.Errorf("Version() = %d, want %d", s.Version(), sourceVersion)
	}
}

func TestNewSource_ZeroOptionsIsUsable(t *testing.T) {
	// The uniform per-source contract: the zero-value Options builds a
	// working Source (a fresh polite HTTP client, embedded communes).
	s := NewSource(Options{})
	if s == nil || s.api == nil || s.communes == nil {
		t.Fatalf("NewSource(Options{}) must wire every dependency, got %+v", s)
	}
}

func TestSource_HappyPath_Commune(t *testing.T) {
	body := loadFixtureMutations(t, "dvfapi_mutations_75107_AD.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/75107/000AD") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{
		HTTP:     hc,
		Geocoder: stubGeocoder{res: banx.GeocodeResult{Lat: 48.85, Lon: 2.31, CityCode: "75107"}},
	})
	// Pre-seed sections so the cadastre primer doesn't hit the network.
	if err := s.Sections().PrimeFromList(context.Background(), "75107", []string{"000AD"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}

	l := gazetteer.Listing{
		Address:      "1 rue de Test",
		City:         "Paris 7e",
		Zip:          "75007",
		PropertyType: gazetteer.PropertyApartment,
	}
	data, err := s.Query(context.Background(), l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	res, ok := data.(*Result)
	if !ok {
		t.Fatalf("Query returned %T, want *Result", data)
	}
	if res.IsEmpty() {
		t.Error("IsEmpty() = true, want false")
	}
	if res.SampleSize < 30 {
		t.Errorf("SampleSize = %d, want ≥ 30 (Paris 7e AD)", res.SampleSize)
	}
	if res.Confidence != ConfidenceHigh {
		t.Errorf("Confidence = %q, want %q", res.Confidence, ConfidenceHigh)
	}
	if res.ValueEURPerM2Cents == nil {
		t.Fatal("nil ValueEURPerM2Cents")
	}
	if *res.ValueEURPerM2Cents < 1_000_000 { // 10 000 €/m² in cents
		t.Errorf("Paris 7e price/m² too low: %d cents", *res.ValueEURPerM2Cents)
	}
	if res.Evidence.LevelUsed != "commune" {
		t.Errorf("Evidence.LevelUsed = %q, want commune", res.Evidence.LevelUsed)
	}
	if res.Evidence.PrimaryINSEE != "75107" {
		t.Errorf("Evidence.PrimaryINSEE = %q, want 75107", res.Evidence.PrimaryINSEE)
	}
	if res.Evidence.TypeLocalFilter != "Appartement" {
		t.Errorf("Evidence.TypeLocalFilter = %q, want Appartement", res.Evidence.TypeLocalFilter)
	}
	if res.Evidence.INSEEResolutionSource != "ban_forward" {
		t.Errorf("Evidence.INSEEResolutionSource = %q, want ban_forward", res.Evidence.INSEEResolutionSource)
	}
}

func TestSource_UnsupportedPropertyType(t *testing.T) {
	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{HTTP: hc, Geocoder: stubGeocoder{}})
	l := gazetteer.Listing{
		Address:      "x",
		City:         "Paris",
		PropertyType: gazetteer.PropertyLand,
	}
	_, err := s.Query(context.Background(), l)
	if !errors.Is(err, gazetteer.ErrUnsupportedPropertyType) {
		t.Errorf("Query(land) = %v, want wraps ErrUnsupportedPropertyType", err)
	}
}

func TestSource_InsufficientInputs_NoGeocoder(t *testing.T) {
	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{HTTP: hc})
	l := gazetteer.Listing{
		Address:      "1 rue test",
		City:         "Paris",
		PropertyType: gazetteer.PropertyApartment,
	}
	_, err := s.Query(context.Background(), l)
	if !errors.Is(err, gazetteer.ErrInsufficientInputs) {
		t.Errorf("Query(no geocoder) = %v, want wraps ErrInsufficientInputs", err)
	}
}

func TestSource_InsufficientInputs_NoAddress(t *testing.T) {
	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{HTTP: hc, Geocoder: stubGeocoder{}})
	l := gazetteer.Listing{
		PropertyType: gazetteer.PropertyApartment,
	}
	_, err := s.Query(context.Background(), l)
	if !errors.Is(err, gazetteer.ErrInsufficientInputs) {
		t.Errorf("Query(empty) = %v, want wraps ErrInsufficientInputs", err)
	}
}

func TestSource_INSEEListingShortCircuit(t *testing.T) {
	body := loadFixtureMutations(t, "dvfapi_mutations_75107_AD.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/75107/000AD") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{HTTP: hc}) // no Geocoder
	if err := s.Sections().PrimeFromList(context.Background(), "75107", []string{"000AD"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}

	l := gazetteer.Listing{
		INSEE:        "75107",
		PropertyType: gazetteer.PropertyApartment,
	}
	data, err := s.Query(context.Background(), l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	res := data.(*Result)
	if res.Evidence.INSEEResolutionSource != "listing" {
		t.Errorf("Evidence.INSEEResolutionSource = %q, want listing", res.Evidence.INSEEResolutionSource)
	}
}

func TestSource_AddressRadius(t *testing.T) {
	res := queryAddressRadius(t, banx.PrecisionHouseNumber)
	if res.Evidence.LevelUsed != "address_radius" {
		t.Errorf("LevelUsed = %q, want address_radius", res.Evidence.LevelUsed)
	}
	if res.Evidence.RadiusM != DVFAddressRadiusMeters {
		t.Errorf("RadiusM = %v, want %v", res.Evidence.RadiusM, DVFAddressRadiusMeters)
	}
	if res.Evidence.AuctionLat == nil || *res.Evidence.AuctionLat != 48.8580 {
		t.Errorf("AuctionLat = %v, want 48.8580", res.Evidence.AuctionLat)
	}
	if res.Evidence.NUniqueParcelles == 0 {
		t.Error("NUniqueParcelles = 0, want > 0")
	}
}

// TestSource_AddressRadius_CommuneCentreIsNotAnAddress: BAN answers an
// unknown street with the commune centre. A 500 m disk around the mairie is a
// sample of the mairie's quartier, not of the address, yet it used to win the
// address_radius tier and publish at ConfidenceHigh. Coordinates coarser than
// a street now skip the tier, so the reading falls to the commune level it
// actually describes.
func TestSource_AddressRadius_CommuneCentreIsNotAnAddress(t *testing.T) {
	for _, p := range []banx.Precision{banx.PrecisionMunicipality, banx.PrecisionLocality} {
		res := queryAddressRadius(t, p)
		if res.Evidence.LevelUsed != "commune" {
			t.Errorf("precision %q: LevelUsed = %q, want commune", p, res.Evidence.LevelUsed)
		}
		if res.Evidence.RadiusM != 0 || res.Evidence.AuctionLat != nil {
			t.Errorf("precision %q: radius evidence %v/%v, want none", p, res.Evidence.RadiusM, res.Evidence.AuctionLat)
		}
	}
	if res := queryAddressRadius(t, banx.PrecisionStreet); res.Evidence.LevelUsed != "address_radius" {
		t.Errorf("street precision: LevelUsed = %q, want address_radius", res.Evidence.LevelUsed)
	}
}

// queryAddressRadius runs one Query over a 16-sale pool clustered on the
// listing's point, with the listing's coordinates reported at precision p.
func queryAddressRadius(t *testing.T, p banx.Precision) *Result {
	t.Helper()
	// Synthesize a tight 16-mutation pool clustered around (lat, lon)
	// so the address_radius tier wins.
	mLat := 48.8580
	mLon := 2.3050
	const insee = "75107"
	const sec = "000AD"
	resp := MutationsResponse{}
	for i := range 16 {
		s := 50.0
		v := 12000.0 * s
		lat := mLat + float64(i)*0.00003
		lon := mLon + float64(i)*0.00003
		resp.Data = append(resp.Data, Mutation{
			IDMutation:        "ar-" + strings.Repeat("x", i+1),
			DateMutation:      "2024-06-15",
			NatureMutation:    NatureMutationVente,
			ValeurFonciere:    &v,
			TypeLocal:         "Appartement",
			SurfaceReelleBati: &s,
			CodeCommune:       insee,
			IDParcelle:        insee + "000AD000" + string(rune('A'+i)),
			SectionPrefixe:    sec,
			Latitude:          &lat,
			Longitude:         &lon,
		})
	}
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/"+insee+"/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	src := mustNewSource(t, Options{
		HTTP:     hc,
		Geocoder: stubGeocoder{res: banx.GeocodeResult{Lat: mLat, Lon: mLon, CityCode: insee}},
	})
	if err := src.Sections().PrimeFromList(context.Background(), insee, []string{sec}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}
	// Prime the section GEOMETRY too. Without it sectionsNearPoint falls
	// through to the live cadastre API - the one network call left in this
	// package's tests - and came back with every real section of the 7e, each
	// of which this stub answers with the SAME 16 mutations. The tier then
	// scored one sale dozens of times over, which the single-built-local rule
	// now (rightly) refuses. Priming keeps the test hermetic and leaves the
	// disk holding exactly the section it is meant to.
	if err := src.Sections().PrimeGeos(context.Background(), insee, []SectionGeo{{
		Code: sec,
		Box:  geopoly.BBox{MinLat: mLat - 0.01, MaxLat: mLat + 0.01, MinLon: mLon - 0.01, MaxLon: mLon + 0.01},
	}}); err != nil {
		t.Fatalf("PrimeGeos: %v", err)
	}

	lat := mLat
	lon := mLon
	surf := 50.0
	l := gazetteer.Listing{
		Address:      "10 rue Test",
		City:         "Paris 7e",
		Zip:          "75007",
		PropertyType: gazetteer.PropertyApartment,
		Lat:          &lat,
		Lon:          &lon,
		SurfaceM2:    &surf,

		CoordPrecision: p,
	}
	data, err := src.Query(context.Background(), l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	return data.(*Result)
}

func TestSource_CircuitTripped_ShortCircuits(t *testing.T) {
	hc := newHTTPClient(t)
	tripped := &atomic.Bool{}
	s := mustNewSource(t, Options{
		HTTP:           hc,
		Geocoder:       stubGeocoder{res: banx.GeocodeResult{Lat: 48.85, Lon: 2.31, CityCode: "75107"}},
		CircuitTripped: tripped,
	})
	tripped.Store(true)

	l := gazetteer.Listing{
		Address:      "1 rue test",
		PropertyType: gazetteer.PropertyApartment,
	}
	_, err := s.Query(context.Background(), l)
	if !errors.Is(err, ErrCircuitTripped) {
		t.Errorf("Query(circuit tripped) = %v, want ErrCircuitTripped", err)
	}
	if !errors.Is(err, gazetteer.ErrSourceCircuitTripped) {
		t.Errorf("Query(circuit tripped) does not unwrap to gazetteer.ErrSourceCircuitTripped: %v", err)
	}
}

func TestErrCircuitTripped_WrapsCanonical(t *testing.T) {
	if !errors.Is(ErrCircuitTripped, gazetteer.ErrSourceCircuitTripped) {
		t.Fatalf("dvf.ErrCircuitTripped must wrap gazetteer.ErrSourceCircuitTripped")
	}
}

func TestSource_CustomSectionCache(t *testing.T) {
	body := loadFixtureMutations(t, "dvfapi_mutations_75107_AD.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/75107/000AD") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	cache := memcache.New()
	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{
		HTTP:         hc,
		Geocoder:     stubGeocoder{res: banx.GeocodeResult{CityCode: "75107"}},
		SectionCache: cache,
	})
	if err := s.Sections().PrimeFromList(context.Background(), "75107", []string{"000AD"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}
	// The same key should be visible through the custom cache.
	got, err := cache.Get(context.Background(), CacheKeyPrefix+"75107")
	if err != nil {
		t.Fatalf("cache.Get: %v", err)
	}
	if len(got.Value) == 0 {
		t.Error("cache row has empty value")
	}
}

func TestSource_TransportCircuit_TripsOnDeadline(t *testing.T) {
	// Drive the API client through an httptest server that hangs;
	// per-call deadline timeouts tick the TransportCircuit and flip
	// the shared atomic after the threshold. 5xx responses are NOT
	// transport-level and (correctly) do not advance the streak.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	prev := APICallTimeout
	APICallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { APICallTimeout = prev })

	hc, err := httpx.New(httpx.Options{MaxRetries: -1})
	if err != nil {
		t.Fatalf("httpx.New: %v", err)
	}
	t.Cleanup(func() { _ = hc.Close() })
	tripped := &atomic.Bool{}
	tc := circuit.NewTransportCircuit(Name, 2, tripped, nil)
	api := NewAPI(hc, tc)

	for range 3 {
		_, _ = api.GetMutations(context.Background(), "75107", "000AD")
	}
	if !tripped.Load() {
		t.Error("expected circuit tripped after 3 consecutive deadlines, got false")
	}
}

func TestSource_Registry(t *testing.T) {
	factory := gazetteer.Lookup(Name)
	if factory == nil {
		t.Fatal("gazetteer.Lookup(dvf) = nil, want registered factory")
	}
	v := factory()
	if _, ok := v.(*Result); !ok {
		t.Errorf("factory() = %T, want *Result", v)
	}
}

func TestSource_From(t *testing.T) {
	d := gazetteer.Dossier{
		Results: map[string]gazetteer.Result{
			Name: {
				Name: Name,
				Data: &Result{SampleSize: 5, Confidence: ConfidenceLow},
			},
		},
	}
	r, ok := gazetteer.Get[*Result](d, Name)
	if !ok {
		t.Fatal("From() = false, want true")
	}
	if r.SampleSize != 5 {
		t.Errorf("SampleSize = %d, want 5", r.SampleSize)
	}
}

// TestEnricher_Enrich_HappyPath is a smoke-test for the atomic Query
// helper that mirrors the source-test paths but at the package level.
func TestQueryHelper_Smoke(t *testing.T) {
	body := loadFixtureMutations(t, "dvfapi_mutations_75107_AD.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/75107/000AD") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	cache := memcache.New()
	// Pre-prime sections directly into cache.
	d := NewSectionDiscoverer(cache, nil)
	if err := d.PrimeFromList(context.Background(), "75107", []string{"000AD"}); err != nil {
		t.Fatalf("Prime: %v", err)
	}

	res, err := Query(context.Background(), Options{
		HTTP:         hc,
		Geocoder:     stubGeocoder{res: banx.GeocodeResult{CityCode: "75107"}},
		SectionCache: cache,
	}, gazetteer.Listing{
		INSEE:        "75107",
		PropertyType: gazetteer.PropertyApartment,
		AsOf:         time.Now(),
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.IsEmpty() {
		t.Error("Result IsEmpty=true, want false")
	}
}

// TestSource_CommercialNoSurface verifies that a commercial listing with no
// surface_m2 and no lat/lon (only zip+city as address) is not blocked by
// ErrUnsupportedPropertyType, and that the address-doubling fix in
// resolveINSEE produces a high-scoring geocode result.
func TestSource_CommercialNoSurface(t *testing.T) {
	body := loadFixtureMutations(t, "dvfapi_mutations_77379_AB_commercial.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/77379/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	// Geocoder returns INSEE 77379 (Provins) with high confidence,
	// simulating what BAN returns when the address is "77160 Provins"
	// rather than the doubled "77160 Provins 77160 Provins".
	gc := stubGeocoder{res: banx.GeocodeResult{CityCode: "77379", Score: 0.95}}
	s := mustNewSource(t, Options{HTTP: hc, Geocoder: gc})
	if err := s.Sections().PrimeFromList(context.Background(), "77379", []string{"000AB"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}

	// Listing mirrors auction 124009: zip+city address, no lat/lon, no surface.
	l := gazetteer.Listing{
		Address:      "77160 Provins",
		City:         "Provins",
		Zip:          "77160",
		PropertyType: gazetteer.PropertyCommercial,
		// SurfaceM2 intentionally nil
		// Lat/Lon intentionally nil
	}
	data, err := s.Query(context.Background(), l)
	if err != nil {
		t.Fatalf("Query(commercial, no surface, no lat/lon) = %v, want nil", err)
	}
	res, ok := data.(*Result)
	if !ok {
		t.Fatalf("Query returned %T, want *Result", data)
	}
	if res.IsEmpty() {
		t.Error("IsEmpty() = true, want false for commercial with 30 mutations")
	}
	if res.Evidence.TypeLocalFilter != MapPropertyTypeToDVF("commercial") {
		t.Errorf("TypeLocalFilter = %q, want %q", res.Evidence.TypeLocalFilter, MapPropertyTypeToDVF("commercial"))
	}
}

// TestSource_FractionalSurfaceNotTruncated pins the rounding-vs-truncation
// fix on the total-value computation. The previous code did
// `int64(perM2Cents) * int64(*l.SurfaceM2)` which silently floors a
// 90.5 m² surface to 90 m², discarding up to 0.99 m² of value on every
// non-integer surface. The new code rounds the float product.
//
// The test builds a synthetic single-row body so the median price/m² is
// exactly 5 000 €. For a 90.5 m² surface, the expected total is
// 5 000 × 90.5 = 452 500 € = 45 250 000 cents. The old truncating code
// returned 45 000 000 cents (250 000 cents short = 2 500 €).
func TestSource_FractionalSurfaceNotTruncated(t *testing.T) {
	// Build a body with 12 identical mutations so the address_radius
	// tier (MinSample 12) succeeds even without coords -- but actually
	// we don't have coords, so the commune tier will win (MinSample 10).
	// 12 rows ensures we're well above both floors.
	var rows []map[string]any
	for i := range 12 {
		rows = append(rows, map[string]any{
			"id_mutation":         "x" + string(rune('a'+i)),
			"date_mutation":       "2025-01-01",
			"nature_mutation":     "Vente",
			"valeur_fonciere":     250000.0,
			"type_local":          "Appartement",
			"surface_reelle_bati": 50.0,
			"id_parcelle":         "p_" + string(rune('a'+i)), // distinct so parcelle cap doesn't kick in
		})
	}
	bodyMap := map[string]any{"data": rows}
	body, _ := json.Marshal(bodyMap)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	hc := newHTTPClient(t)
	s := mustNewSource(t, Options{
		HTTP:     hc,
		Geocoder: stubGeocoder{res: banx.GeocodeResult{CityCode: "75107"}},
	})
	if err := s.Sections().PrimeFromList(context.Background(), "75107", []string{"000AD"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}

	surface := 90.5
	l := gazetteer.Listing{
		Address:      "1 rue test",
		City:         "Paris 7e",
		Zip:          "75007",
		PropertyType: gazetteer.PropertyApartment,
		SurfaceM2:    &surface,
	}
	data, err := s.Query(context.Background(), l)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	res := data.(*Result)
	if res.ValueEURPerM2Cents == nil {
		t.Fatal("nil ValueEURPerM2Cents")
	}
	if *res.ValueEURPerM2Cents != 500_000 {
		t.Errorf("ValueEURPerM2Cents = %d, want 500_000 (5_000 €/m²)", *res.ValueEURPerM2Cents)
	}
	if res.ValueEURCents == nil {
		t.Fatal("nil ValueEURCents")
	}
	want := int64(45_250_000) // 5_000 × 90.5 × 100
	if *res.ValueEURCents != want {
		t.Errorf("ValueEURCents = %d, want %d (5_000 × 90.5 × 100, not truncated to 90 m²)",
			*res.ValueEURCents, want)
	}
}

// TestSource_PLMParentINSEERefusedWithoutArrondissementZip pins that passing a
// Paris/Lyon/Marseille parent commune INSEE (75056/69123/13055) without an
// arrondissement postal code is rejected with ErrInsufficientInputs instead of
// hitting 404 on cadastre-etalab and falling through to the 5 km neighborhood
// tier.
func TestSource_PLMParentINSEERefusedWithoutArrondissementZip(t *testing.T) {
	s := mustNewSource(t, Options{})
	for _, parent := range []string{"75056", "69123", "13055"} {
		t.Run(parent, func(t *testing.T) {
			_, err := s.Query(context.Background(), gazetteer.Listing{
				INSEE:        parent,
				PropertyType: gazetteer.PropertyApartment,
			})
			if !errors.Is(err, gazetteer.ErrInsufficientInputs) {
				t.Errorf("Query(INSEE=%s) err = %v, want ErrInsufficientInputs", parent, err)
			}
		})
	}

	// When paired with a valid arrondissement postal code, the parent code
	// resolves to that arrondissement instead of failing.
	var rows []map[string]any
	for i := range 12 {
		rows = append(rows, map[string]any{
			"id_mutation":         "m" + string(rune('a'+i)),
			"date_mutation":       "2025-01-01",
			"nature_mutation":     "Vente",
			"valeur_fonciere":     300000.0,
			"type_local":          "Appartement",
			"surface_reelle_bati": 50.0,
			"id_parcelle":         "q_" + string(rune('a'+i)),
		})
	}
	body, _ := json.Marshal(map[string]any{"data": rows})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/75111/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv.URL+"/mutations")

	s2 := mustNewSource(t, Options{HTTP: newHTTPClient(t)})
	if err := s2.Sections().PrimeFromList(context.Background(), "75111", []string{"000AD"}); err != nil {
		t.Fatalf("PrimeFromList: %v", err)
	}
	res, err := s2.QueryResult(context.Background(), gazetteer.Listing{
		INSEE:        "75056",
		Zip:          "75011",
		PropertyType: gazetteer.PropertyApartment,
	})
	if err != nil {
		t.Fatalf("Query(75056 + zip 75011): %v", err)
	}
	if res.Evidence.PrimaryINSEE != "75111" {
		t.Errorf("PrimaryINSEE = %q, want 75111", res.Evidence.PrimaryINSEE)
	}
}
