package geoindex

import (
	"math"
	"reflect"
	"testing"

	"github.com/bpineau/gazetteer/helpers/geopoly"
)

func TestEncodedRoundTrip(t *testing.T) {
	t.Parallel()
	mp := geopoly.MultiPolygon{
		{{{Lon: 2.35, Lat: 48.85}, {Lon: 2.36, Lat: 48.85}, {Lon: 2.36, Lat: 48.86}}, {{Lon: 2.351, Lat: 48.851}, {Lon: 2.352, Lat: 48.851}, {Lon: math.Nextafter(2.352, 3), Lat: 48.852}}},
		{{{Lon: -1, Lat: 0}, {Lon: 1, Lat: 0}, {Lon: 0, Lat: 1}}},
		{},
	}
	e := Encode(mp)
	if err := e.Check(); err != nil {
		t.Fatal(err)
	}
	if got := e.MultiPolygon(); !reflect.DeepEqual(got, mp) {
		t.Errorf("decoded %v, want %v", got, mp)
	}
	for n := range len(e) {
		if e[:n].Check() == nil {
			t.Errorf("a geometry truncated to %d of %d bytes checks", n, len(e))
		}
	}
	if (e + "x").Check() == nil {
		t.Error("trailing bytes check")
	}
}

func TestEncodedFeatureResolvesLikeDecoded(t *testing.T) {
	t.Parallel()
	sq := func(x, y float64) geopoly.MultiPolygon {
		return geopoly.MultiPolygon{{{{Lon: x, Lat: y}, {Lon: x + 1, Lat: y}, {Lon: x + 1, Lat: y + 1}, {Lon: x, Lat: y + 1}}}}
	}
	a, b := sq(0, 0), sq(0.5, 0.5)
	plain := New([]Feature[string]{NewFeature("a", a), NewFeature("b", b)})
	enc := New([]Feature[string]{NewEncodedFeature("a", Encode(a), a.Bound()), NewEncodedFeature("b", Encode(b), b.Bound())})
	for _, p := range [][2]float64{{0.2, 0.2}, {0.7, 0.7}, {1.2, 1.2}, {5, 5}, {0.5, 1.4}} {
		g1, ok1 := plain.Resolve(p[1], p[0])
		g2, ok2 := enc.Resolve(p[1], p[0])
		n1, d1, k1 := plain.Nearest(p[1], p[0], 500_000)
		n2, d2, k2 := enc.Nearest(p[1], p[0], 500_000)
		if g1 != g2 || ok1 != ok2 || n1 != n2 || d1 != d2 || k1 != k2 {
			t.Errorf("%v: plain (%q %v %q %v %v), encoded (%q %v %q %v %v)", p, g1, ok1, n1, d1, k1, g2, ok2, n2, d2, k2)
		}
	}
}
