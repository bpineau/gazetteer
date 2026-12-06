package rnc

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"container/list"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Archive format (v2, per-commune ZIP with columnar binary members):
//
// The archive is a standard ZIP file compressed with Deflate level 9
// (flate.BestCompression). It contains:
//   - "manifest.json": JSON object holding Format (= 2), Meta, per-commune
//     row Counts (5-char INSEE -> row count), and 5 deduplicated string
//     dictionaries (Syndic, Mandat, Constr, QPVCode, QPVName).
//   - One member per 5-char INSEE code, storing that commune's copropriétés
//     in upstream order using a self-checked columnar binary layout:
//       1. 4-byte magic: "RNC2"
//       2. Row count N (uvarint; must match manifest Counts[insee])
//       3. Ordinals: N uvarints, delta-encoded (delta >= 1 from previous
//          ordinal starting at -1, so Load() restores exact national order)
//       4. Booleans: N bytes (bits 0..5 = CoproAidee, SyndicatCooperatif,
//          ResidenceService, DansACV, DansPVD, DansPDP; bits 6..7 must be 0)
//       5. Immatriculation: N length-prefixed UTF-8 strings
//       6. Coordinates: N pairs using 1e6 fixed-point delta zigzag varints
//          (dLat, dLon from previous scaled pair starting at 0,0); when a
//          float64 pair is not bit-exact at 1e6, dLat is math.MinInt64
//          followed by 16 raw little-endian IEEE-754 float64 bytes (Lat, Lon)
//       7. LotsTotal, LotsHabitation, LotsStationnement: 3 * N zigzag varints
//       8. Dictionary columns: 5 * N uvarints (TypeSyndic, MandatEnCours,
//          ConstructionPeriod, QPVCode, QPVName; 0 = "", k >= 1 -> dict[k-1])
//       9. MandatFin, VoieNorm, NomUsage: 3 * N length-prefixed strings
//      10. VoiesComp: N string slices (uvarint count + count strings)
//      11. Parcelles: N parcel slices (uvarint count + count tagged strings:
//          tag 0 = literal string, tag 1 = suffix after the 5-char INSEE code)
//
// Any truncated varint/slice, out-of-range dictionary code, bad magic, bad bool
// bit, count mismatch, or trailing byte returns an error (never panics).

const (
	archiveFormatVersion  = 2
	memberMagic           = "RNC2"
	coordScale            = 1e6
	coordFallbackSentinel = math.MinInt64
	// Smallest valid row in v2 columnar binary is 18 bytes:
	// 1 (ord) + 1 (bools) + 1 (imm) + 2 (coords) + 3 (lots) + 5 (dicts) + 5 (strings/slices).
	minBytesPerRow = 18
)

// Each ZIP member contains one commune in upstream order. Ordinals allow
// callers of Load to reconstruct the original national slice as well.
type archiveRow struct {
	Entry
	Ordinal int
}

type manifest struct {
	Meta
	Format  int            `json:"format"`
	Syndic  []string       `json:"syndic,omitempty"`
	Mandat  []string       `json:"mandat,omitempty"`
	Constr  []string       `json:"constr,omitempty"`
	QPVCode []string       `json:"qpv_code,omitempty"`
	QPVName []string       `json:"qpv_name,omitempty"`
	Counts  map[string]int `json:"counts"`
}

type dictBuilder struct {
	byVal map[string]uint32
	list  []string
}

func newDictBuilder() *dictBuilder {
	return &dictBuilder{byVal: make(map[string]uint32)}
}

func (d *dictBuilder) code(s string) uint32 {
	if s == "" {
		return 0
	}
	if id, ok := d.byVal[s]; ok {
		return id
	}
	d.list = append(d.list, s)
	id := uint32(len(d.list)) // 1-based; 0 represents ""
	d.byVal[s] = id
	return id
}

func appendLenStr(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func encodeCommuneMember(code string, entries []Entry, positions []int,
	dSyndic, dMandat, dConstr, dQPVCode, dQPVName *dictBuilder,
) []byte {
	n := len(positions)
	b := make([]byte, 0, len(memberMagic)+n*64)
	b = append(b, memberMagic...)
	b = binary.AppendUvarint(b, uint64(n))

	// Column 1: delta-encoded ordinals.
	prevOrd := -1
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(pos-prevOrd))
		prevOrd = pos
	}

	// Column 2: packed booleans (1 byte/row).
	for _, pos := range positions {
		e := &entries[pos]
		var fl byte
		if e.CoproAidee {
			fl |= 1 << 0
		}
		if e.SyndicatCooperatif {
			fl |= 1 << 1
		}
		if e.ResidenceService {
			fl |= 1 << 2
		}
		if e.DansACV {
			fl |= 1 << 3
		}
		if e.DansPVD {
			fl |= 1 << 4
		}
		if e.DansPDP {
			fl |= 1 << 5
		}
		b = append(b, fl)
	}

	// Column 3: Immatriculation.
	for _, pos := range positions {
		b = appendLenStr(b, entries[pos].Immatriculation)
	}

	// Column 4: Lat, Lon (1e6 delta zigzag varints with bit-exact float64 fallback).
	var prevLat, prevLon int64
	for _, pos := range positions {
		e := &entries[pos]
		latI := int64(math.Round(e.Lat * coordScale))
		lonI := int64(math.Round(e.Lon * coordScale))
		dLat := latI - prevLat
		if dLat != coordFallbackSentinel &&
			float64(latI)/coordScale == e.Lat &&
			float64(lonI)/coordScale == e.Lon {
			b = binary.AppendVarint(b, dLat)
			b = binary.AppendVarint(b, lonI-prevLon)
			prevLat, prevLon = latI, lonI
		} else {
			b = binary.AppendVarint(b, coordFallbackSentinel)
			b = binary.LittleEndian.AppendUint64(b, math.Float64bits(e.Lat))
			b = binary.LittleEndian.AppendUint64(b, math.Float64bits(e.Lon))
		}
	}

	// Column 5: Lots counts.
	for _, pos := range positions {
		b = binary.AppendVarint(b, int64(entries[pos].LotsTotal))
	}
	for _, pos := range positions {
		b = binary.AppendVarint(b, int64(entries[pos].LotsHabitation))
	}
	for _, pos := range positions {
		b = binary.AppendVarint(b, int64(entries[pos].LotsStationnement))
	}

	// Column 6: Dictionary codes.
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(dSyndic.code(entries[pos].TypeSyndic)))
	}
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(dMandat.code(entries[pos].MandatEnCours)))
	}
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(dConstr.code(entries[pos].ConstructionPeriod)))
	}
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(dQPVCode.code(entries[pos].QPVCode)))
	}
	for _, pos := range positions {
		b = binary.AppendUvarint(b, uint64(dQPVName.code(entries[pos].QPVName)))
	}

	// Column 7-9: MandatFin, VoieNorm, NomUsage.
	for _, pos := range positions {
		b = appendLenStr(b, entries[pos].MandatFin)
	}
	for _, pos := range positions {
		b = appendLenStr(b, entries[pos].VoieNorm)
	}
	for _, pos := range positions {
		b = appendLenStr(b, entries[pos].NomUsage)
	}

	// Column 10: VoiesComp.
	for _, pos := range positions {
		vc := entries[pos].VoiesComp
		b = binary.AppendUvarint(b, uint64(len(vc)))
		for _, s := range vc {
			b = appendLenStr(b, s)
		}
	}

	// Column 11: Parcelles (tag 1 strips matching INSEE prefix, tag 0 literal).
	for _, pos := range positions {
		ps := entries[pos].Parcelles
		b = binary.AppendUvarint(b, uint64(len(ps)))
		for _, p := range ps {
			if strings.HasPrefix(p, code) && len(p) > len(code) {
				b = append(b, 1)
				b = appendLenStr(b, p[len(code):])
			} else {
				b = append(b, 0)
				b = appendLenStr(b, p)
			}
		}
	}
	return b
}

// binReader decodes a columnar commune member with strict bounds checks so
// corrupt or truncated input always surfaces as an error.
type binReader struct {
	b []byte
}

func (r *binReader) readByte() (byte, error) {
	if len(r.b) == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v, nil
}

func (r *binReader) readUvarint() (uint64, error) {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		return 0, errors.New("corrupt uvarint")
	}
	r.b = r.b[n:]
	return v, nil
}

func (r *binReader) readVarint() (int64, error) {
	v, n := binary.Varint(r.b)
	if n <= 0 {
		return 0, errors.New("corrupt varint")
	}
	r.b = r.b[n:]
	return v, nil
}

func (r *binReader) readUint64() (uint64, error) {
	if len(r.b) < 8 {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.LittleEndian.Uint64(r.b[:8])
	r.b = r.b[8:]
	return v, nil
}

func (r *binReader) readString() (string, error) {
	n, err := r.readUvarint()
	if err != nil {
		return "", err
	}
	if n > uint64(len(r.b)) {
		return "", io.ErrUnexpectedEOF
	}
	if n == 0 {
		return "", nil
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s, nil
}

func (r *binReader) readDict(dict []string) (string, error) {
	id, err := r.readUvarint()
	if err != nil {
		return "", err
	}
	if id == 0 {
		return "", nil
	}
	if id > uint64(len(dict)) {
		return "", fmt.Errorf("dictionary index %d out of range (%d)", id, len(dict))
	}
	return dict[id-1], nil
}

func writeArchive(dst io.Writer, idx *Index) error {
	idx.buildLookups()
	zw := zip.NewWriter(dst)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestCompression)
	})
	dSyndic := newDictBuilder()
	dMandat := newDictBuilder()
	dConstr := newDictBuilder()
	dQPVCode := newDictBuilder()
	dQPVName := newDictBuilder()

	m := manifest{
		Meta:   idx.Meta,
		Format: archiveFormatVersion,
		Counts: make(map[string]int, len(idx.ByInsee)),
	}
	for _, code := range slices.Sorted(maps.Keys(idx.ByInsee)) {
		positions := idx.ByInsee[code]
		m.Counts[code] = len(positions)
		w, err := zw.Create(code)
		if err != nil {
			return err
		}
		buf := encodeCommuneMember(code, idx.Copros, positions, dSyndic, dMandat, dConstr, dQPVCode, dQPVName)
		if _, err := w.Write(buf); err != nil {
			return err
		}
	}
	m.Syndic = dSyndic.list
	m.Mandat = dMandat.list
	m.Constr = dConstr.list
	m.QPVCode = dQPVCode.list
	m.QPVName = dQPVName.list

	w, err := zw.Create("manifest.json")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(w).Encode(m); err != nil {
		return err
	}
	return zw.Close()
}

type archive struct {
	manifest
	files map[string]*zip.File
	// A bounded decoded cache serves repeated visits to nearby communes.
	// mu guards the cache only: decoding runs outside it, so a cold commune
	// never stalls queries on other communes.
	mu      sync.Mutex
	recent  list.List
	cached  map[string]*list.Element
	pending map[string]*decoding
	weight  int64
	budget  int64
}

// decoding is a commune being decoded outside the lock. Concurrent callers
// for the same commune wait on done and share its outcome.
type decoding struct {
	done chan struct{}
	idx  *Index
	err  error
}

type cachedCommune struct {
	code   string
	index  *Index
	weight int64
}

// Charge the backing array plus the uncompressed member size as an allowance
// for decoded strings and slices. This is a cache budget, not a process limit.
const defaultCommuneCacheBytes = 64 << 20

var entrySize = int64(reflect.TypeFor[Entry]().Size())

func openArchive(r io.ReaderAt, size int64) (*archive, error) {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	a := &archive{files: make(map[string]*zip.File, len(z.File))}
	for _, f := range z.File {
		if a.files[f.Name] != nil {
			return nil, fmt.Errorf("duplicate RNC member %q", f.Name)
		}
		a.files[f.Name] = f
	}
	f := a.files["manifest.json"]
	if f == nil {
		return nil, errors.New("missing RNC manifest")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	// Reading to EOF also verifies the member CRC.
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &a.manifest); err != nil {
		return nil, err
	}
	if a.Format != archiveFormatVersion {
		return nil, fmt.Errorf("unsupported RNC archive format %d (want %d)", a.Format, archiveFormatVersion)
	}
	delete(a.files, f.Name)
	total := 0
	for code, n := range a.Counts {
		if a.files[code] == nil || len(code) != 5 || n <= 0 ||
			a.files[code].UncompressedSize64 < uint64(len(memberMagic)) ||
			uint64(n) > (a.files[code].UncompressedSize64-uint64(len(memberMagic)))/minBytesPerRow {
			return nil, fmt.Errorf("invalid RNC manifest entry %q", code)
		}
		total += n
	}
	if total <= 0 || total != a.RowCount || len(a.files) != len(a.Counts) {
		return nil, errors.New("inconsistent RNC manifest counts")
	}
	return a.withCacheBudget(defaultCommuneCacheBytes), nil
}

// withCacheBudget shares the immutable directory and compressed members.
// Each returned archive retains its own set of decoded communes.
func (a *archive) withCacheBudget(budget int64) *archive {
	return &archive{
		manifest: a.manifest, files: a.files, budget: budget,
		cached: make(map[string]*list.Element), pending: make(map[string]*decoding),
	}
}

func (a *archive) decodeCommuneBytes(code string, data []byte) ([]Entry, []int, error) {
	if len(data) < len(memberMagic) || string(data[:len(memberMagic)]) != memberMagic {
		return nil, nil, fmt.Errorf("RNC commune %s: bad member magic", code)
	}
	r := binReader{b: data[len(memberMagic):]}
	wantN := a.Counts[code]
	rawN, err := r.readUvarint()
	if err != nil || rawN != uint64(wantN) {
		return nil, nil, fmt.Errorf("RNC commune %s: wrong row count", code)
	}
	n := wantN
	ords := make([]int, n)
	rows := make([]Entry, n)

	// Column 1: delta-encoded ordinals.
	prevOrd := -1
	for i := range n {
		delta, err := r.readUvarint()
		if err != nil || delta == 0 || delta > uint64(a.RowCount) {
			return nil, nil, fmt.Errorf("RNC commune %s: invalid ordinal", code)
		}
		ord := prevOrd + int(delta)
		if ord <= prevOrd || ord >= a.RowCount {
			return nil, nil, fmt.Errorf("RNC commune %s: ordinal out of range", code)
		}
		ords[i] = ord
		prevOrd = ord
	}

	// Column 2: packed booleans.
	for i := range n {
		fl, err := r.readByte()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: booleans: %w", code, err)
		}
		if fl&^0x3f != 0 {
			return nil, nil, fmt.Errorf("RNC commune %s: reserved boolean bits set", code)
		}
		e := &rows[i]
		e.INSEE = code
		e.CoproAidee = fl&(1<<0) != 0
		e.SyndicatCooperatif = fl&(1<<1) != 0
		e.ResidenceService = fl&(1<<2) != 0
		e.DansACV = fl&(1<<3) != 0
		e.DansPVD = fl&(1<<4) != 0
		e.DansPDP = fl&(1<<5) != 0
	}

	// Column 3: Immatriculation.
	for i := range n {
		s, err := r.readString()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: immatriculation: %w", code, err)
		}
		rows[i].Immatriculation = s
	}

	// Column 4: Coordinates.
	var prevLat, prevLon int64
	for i := range n {
		dLat, err := r.readVarint()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: lat: %w", code, err)
		}
		if dLat == coordFallbackSentinel {
			latBits, err := r.readUint64()
			if err != nil {
				return nil, nil, fmt.Errorf("RNC commune %s: lat fallback: %w", code, err)
			}
			lonBits, err := r.readUint64()
			if err != nil {
				return nil, nil, fmt.Errorf("RNC commune %s: lon fallback: %w", code, err)
			}
			rows[i].Lat = math.Float64frombits(latBits)
			rows[i].Lon = math.Float64frombits(lonBits)
			continue
		}
		dLon, err := r.readVarint()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: lon: %w", code, err)
		}
		prevLat += dLat
		prevLon += dLon
		rows[i].Lat = float64(prevLat) / coordScale
		rows[i].Lon = float64(prevLon) / coordScale
	}

	// Column 5: Lots counts.
	for i := range n {
		v, err := r.readVarint()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: lots_total: %w", code, err)
		}
		rows[i].LotsTotal = int(v)
	}
	for i := range n {
		v, err := r.readVarint()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: lots_hab: %w", code, err)
		}
		rows[i].LotsHabitation = int(v)
	}
	for i := range n {
		v, err := r.readVarint()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: lots_stat: %w", code, err)
		}
		rows[i].LotsStationnement = int(v)
	}

	// Column 6: Dictionary columns.
	for i := range n {
		s, err := r.readDict(a.Syndic)
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: syndic: %w", code, err)
		}
		rows[i].TypeSyndic = s
	}
	for i := range n {
		s, err := r.readDict(a.Mandat)
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: mandat: %w", code, err)
		}
		rows[i].MandatEnCours = s
	}
	for i := range n {
		s, err := r.readDict(a.Constr)
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: constr: %w", code, err)
		}
		rows[i].ConstructionPeriod = s
	}
	for i := range n {
		s, err := r.readDict(a.QPVCode)
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: qpv_code: %w", code, err)
		}
		rows[i].QPVCode = s
	}
	for i := range n {
		s, err := r.readDict(a.QPVName)
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: qpv_name: %w", code, err)
		}
		rows[i].QPVName = s
	}

	// Columns 7-9: MandatFin, VoieNorm, NomUsage.
	for i := range n {
		s, err := r.readString()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: mandat_fin: %w", code, err)
		}
		rows[i].MandatFin = s
	}
	for i := range n {
		s, err := r.readString()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: voie_norm: %w", code, err)
		}
		rows[i].VoieNorm = s
	}
	for i := range n {
		s, err := r.readString()
		if err != nil {
			return nil, nil, fmt.Errorf("RNC commune %s: nom_usage: %w", code, err)
		}
		rows[i].NomUsage = s
	}

	// Column 10: VoiesComp.
	for i := range n {
		cnt, err := r.readUvarint()
		if err != nil || cnt > uint64(len(r.b)) {
			return nil, nil, fmt.Errorf("RNC commune %s: voies_comp count", code)
		}
		if cnt == 0 {
			continue
		}
		sl := make([]string, int(cnt))
		for j := range sl {
			s, err := r.readString()
			if err != nil {
				return nil, nil, fmt.Errorf("RNC commune %s: voies_comp: %w", code, err)
			}
			sl[j] = s
		}
		rows[i].VoiesComp = sl
	}

	// Column 11: Parcelles.
	for i := range n {
		cnt, err := r.readUvarint()
		if err != nil || cnt > uint64(len(r.b)) {
			return nil, nil, fmt.Errorf("RNC commune %s: parcelles count", code)
		}
		if cnt == 0 {
			continue
		}
		sl := make([]string, int(cnt))
		for j := range sl {
			tag, err := r.readByte()
			if err != nil {
				return nil, nil, fmt.Errorf("RNC commune %s: parcelle tag: %w", code, err)
			}
			s, err := r.readString()
			if err != nil {
				return nil, nil, fmt.Errorf("RNC commune %s: parcelle: %w", code, err)
			}
			switch tag {
			case 0:
				sl[j] = s
			case 1:
				sl[j] = code + s
			default:
				return nil, nil, fmt.Errorf("RNC commune %s: invalid parcelle tag %d", code, tag)
			}
		}
		rows[i].Parcelles = sl
	}

	if len(r.b) != 0 {
		return nil, nil, fmt.Errorf("RNC commune %s: %d trailing bytes", code, len(r.b))
	}
	return rows, ords, nil
}

func (a *archive) visit(code string, visit func(archiveRow) error) error {
	rc, err := a.files[code].Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	// Reading to EOF also verifies the member CRC.
	data, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("RNC commune %s: %w", code, err)
	}
	rows, ords, err := a.decodeCommuneBytes(code, data)
	if err != nil {
		return err
	}
	for i := range rows {
		if err := visit(archiveRow{Entry: rows[i], Ordinal: ords[i]}); err != nil {
			return err
		}
	}
	return nil
}

func (a *archive) commune(code string) (*Index, error) {
	if a.files[code] == nil {
		return &Index{Meta: a.Meta}, nil
	}
	a.mu.Lock()
	if hit := a.cached[code]; hit != nil {
		a.recent.MoveToFront(hit)
		a.mu.Unlock()
		return hit.Value.(cachedCommune).index, nil
	}
	if d := a.pending[code]; d != nil {
		a.mu.Unlock()
		<-d.done
		return d.idx, d.err
	}
	d := &decoding{done: make(chan struct{})}
	a.pending[code] = d
	a.mu.Unlock()

	d.idx, d.err = a.decode(code)

	a.mu.Lock()
	delete(a.pending, code)
	if d.err == nil {
		a.store(code, d.idx)
	}
	a.mu.Unlock()
	close(d.done)
	return d.idx, d.err
}

func (a *archive) decode(code string) (*Index, error) {
	rc, err := a.files[code].Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("RNC commune %s: %w", code, err)
	}
	rows, _, err := a.decodeCommuneBytes(code, data)
	if err != nil {
		return nil, err
	}
	idx := &Index{Meta: a.Meta, Copros: rows}
	idx.buildLookups()
	return idx, nil
}

// store caches a decoded commune, evicting the least recently used ones to
// stay within the configured budget. A commune larger than the whole budget is
// served but not kept. The caller holds a.mu.
func (a *archive) store(code string, idx *Index) {
	weight := int64(a.files[code].UncompressedSize64) + int64(len(idx.Copros))*entrySize
	if weight > a.budget {
		return
	}
	for a.weight+weight > a.budget {
		victim := a.recent.Remove(a.recent.Back()).(cachedCommune)
		delete(a.cached, victim.code)
		a.weight -= victim.weight
	}
	a.cached[code] = a.recent.PushFront(cachedCommune{code, idx, weight})
	a.weight += weight
}

func (a *archive) all() (*Index, error) {
	idx := &Index{Meta: a.Meta, Copros: make([]Entry, a.RowCount)}
	for code := range a.files {
		err := a.visit(code, func(r archiveRow) error {
			if idx.Copros[r.Ordinal].INSEE != "" {
				return fmt.Errorf("duplicate RNC ordinal %d", r.Ordinal)
			}
			idx.Copros[r.Ordinal] = r.Entry
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	idx.buildLookups()
	return idx, nil
}

// The embedded file supports random access without copying its contents.
// Validation can also pass a temporary file or a sequential reader.
func readArchive(r io.Reader) (*archive, error) {
	if f, ok := r.(interface {
		io.ReaderAt
		Stat() (fs.FileInfo, error)
	}); ok {
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		return openArchive(f, info.Size())
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return openArchive(bytes.NewReader(data), int64(len(data)))
}
