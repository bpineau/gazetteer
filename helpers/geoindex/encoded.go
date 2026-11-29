package geoindex

import (
	"encoding/binary"
	"errors"
	"math"
	"unsafe"

	"github.com/bpineau/gazetteer/helpers/geopoly"
)

// Encoded is a MultiPolygon laid out to be stored in an embedded table and
// read in place (see helpers/fixtab): a little-endian uint32 polygon count,
// then for each polygon its uint32 ring count, then for each ring its uint32
// vertex count followed by its [lon, lat] float64 pairs. Decoding gives back
// exactly the floats that were encoded.
type Encoded string

// Encode lays mp out as an Encoded geometry.
func Encode(mp geopoly.MultiPolygon) Encoded {
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, uint32(len(mp)))
	for _, poly := range mp {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(poly)))
		for _, ring := range poly {
			b = binary.LittleEndian.AppendUint32(b, uint32(len(ring)))
			for _, p := range ring {
				b = binary.LittleEndian.AppendUint64(b, math.Float64bits(p.Lon))
				b = binary.LittleEndian.AppendUint64(b, math.Float64bits(p.Lat))
			}
		}
	}
	return Encoded(b)
}

// errEncoded reports an Encoded geometry whose counts run past its end.
var errEncoded = errors.New("geoindex: truncated encoded geometry")

// Check reports whether e decodes: its counts must exactly cover its bytes.
func (e Encoded) Check() error {
	_, err := e.walk(nil)
	return err
}

// MultiPolygon decodes e. It panics on a geometry that does not Check, which
// a table checks when it is opened.
func (e Encoded) MultiPolygon() geopoly.MultiPolygon {
	mp, err := e.walk(func(n int) []geopoly.Point { return make([]geopoly.Point, 0, n) })
	if err != nil {
		panic(err)
	}
	return mp
}

// walk decodes e, or only checks its layout when alloc is nil. alloc returns
// the storage for all n vertices, which every ring then slices.
func (e Encoded) walk(alloc func(n int) []geopoly.Point) (geopoly.MultiPolygon, error) {
	b := unsafe.Slice(unsafe.StringData(string(e)), len(e)) // read only
	p := 0
	u32 := func() (int, bool) {
		if len(b)-p < 4 {
			return 0, false
		}
		v := binary.LittleEndian.Uint32(b[p:])
		p += 4
		return int(v), true
	}
	// A first pass counts the vertices and checks the layout, so the
	// decoding pass allocates once.
	var total int
	np, ok := u32()
	if !ok {
		return nil, errEncoded
	}
	for range np {
		nr, ok := u32()
		if !ok {
			return nil, errEncoded
		}
		for range nr {
			nv, ok := u32()
			if !ok || (len(b)-p)/16 < nv {
				return nil, errEncoded
			}
			p += 16 * nv
			total += nv
		}
	}
	if p != len(b) {
		return nil, errEncoded
	}
	if alloc == nil {
		return nil, nil
	}
	pts := alloc(total)
	p = 0
	np, _ = u32()
	mp := make(geopoly.MultiPolygon, np)
	for i := range mp {
		nr, _ := u32()
		mp[i] = make(geopoly.Polygon, nr)
		for j := range mp[i] {
			nv, _ := u32()
			start := len(pts)
			for range nv {
				lon := math.Float64frombits(binary.LittleEndian.Uint64(b[p:]))
				lat := math.Float64frombits(binary.LittleEndian.Uint64(b[p+8:]))
				pts = append(pts, geopoly.Point{Lon: lon, Lat: lat})
				p += 16
			}
			mp[i][j] = geopoly.Ring(pts[start:len(pts):len(pts)])
		}
	}
	return mp, nil
}
