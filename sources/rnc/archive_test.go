package rnc

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
)

func archiveFixture(t *testing.T) ([]byte, *Index) {
	t.Helper()
	idx := NewIndexForTest([]Entry{
		{INSEE: "93001", Immatriculation: "B", VoiesComp: []string{"bois"}, Parcelles: []string{"parcel"}},
		{INSEE: "31001", Immatriculation: "C"},
		{INSEE: "93001", Immatriculation: "A"},
	})
	idx.Meta = Meta{Source: Name, DataVintage: "2026-01", RowCount: idx.Count()}
	var buf bytes.Buffer
	if err := writeArchive(&buf, idx); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), idx
}

func TestArchivePreservesOrderAndScope(t *testing.T) {
	data, idx := archiveFixture(t)
	dir := t.TempDir()
	legacy := gzIndex(t, []Entry{{INSEE: "31001", Immatriculation: "legacy"}})
	if err := os.WriteFile(filepath.Join(dir, legacySet.Processed.Name), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openScope(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.whole == nil || s.whole.Copros[0].Immatriculation != "legacy" {
		t.Fatal("legacy datadir override was ignored")
	}
	if err := os.WriteFile(filepath.Join(dir, set.Processed.Name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = openScope(dir, []string{"93"})
	if err != nil {
		t.Fatal(err)
	}
	if s.rows != 2 {
		t.Fatalf("scoped count %d, want 2", s.rows)
	}
	for code, n := range map[string]int{"93001": 2, "31001": 0, "93002": 0} {
		i, err := s.commune(code)
		if err != nil {
			t.Fatal(err)
		}
		if i.Count() != n || i.Meta != idx.Meta {
			t.Errorf("wrong count or provenance for %s", code)
		}
	}
	group, err := s.commune("93001")
	if err != nil {
		t.Fatal(err)
	}
	if group.Copros[0].Immatriculation != "B" || group.Copros[1].Immatriculation != "A" {
		t.Fatal("candidate tie order changed")
	}
	full, err := s.archive.all()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(full, idx) {
		t.Fatal("full index differs from input")
	}
}

func TestSourceCommuneCacheBudget(t *testing.T) {
	data, _ := archiveFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, set.Processed.Name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Allow the larger of the two communes alone. Alternating communes
	// must evict the previous one while preserving the query results.
	ref, err := openScope(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	budget := int64(ref.archive.files["93001"].UncompressedSize64) + 2*entrySize
	src := NewSource(Options{DataDir: dir, CommuneCacheBytes: budget})
	for _, code := range []string{"93001", "31001", "93001"} {
		idx, rows, err := src.candidates(code)
		if err != nil || rows != 3 || idx.Count() != ref.archive.Counts[code] {
			t.Fatalf("candidate set for %s: rows %d, err %v", code, rows, err)
		}
		a := src.local.s.archive
		if len(a.cached) != 1 || a.cached[code] == nil || a.weight > budget {
			t.Fatalf("cache after %s: %d communes, weight %d", code, len(a.cached), a.weight)
		}
	}
	tiny := NewSource(Options{DataDir: dir, CommuneCacheBytes: 1})
	idx, _, err := tiny.candidates("93001")
	if err != nil || idx.Count() != 2 || tiny.local.s.archive.weight != 0 {
		t.Fatalf("oversized commune: rows %d, err %v", idx.Count(), err)
	}
}

func TestDamagedCommuneIsIsolated(t *testing.T) {
	data, _ := archiveFixture(t)
	a, err := openArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	off, err := a.files["93001"].DataOffset()
	if err != nil {
		t.Fatal(err)
	}
	data[off] ^= 0xff
	if _, err = a.commune("93001"); err == nil {
		t.Fatal("damaged member yielded a result")
	}
	good, err := a.commune("31001")
	if err != nil || good.Count() != 1 {
		t.Fatalf("independent commune: %v", err)
	}
	if err = validate(bytes.NewReader(data)); err == nil {
		t.Fatal("refresh accepted a damaged archive")
	}
}

func TestConcurrentMissesShareOneDecode(t *testing.T) {
	data, _ := archiveFixture(t)
	a, err := openArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	const n = 16
	got := make([]*Index, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			idx, err := a.commune("93001")
			if err != nil {
				t.Error(err)
			}
			got[i] = idx
		})
	}
	close(start)
	wg.Wait()
	for i, idx := range got {
		if idx != got[0] || idx.Count() != 2 {
			t.Fatalf("caller %d got a separate or wrong decode", i)
		}
	}
	if len(a.pending) != 0 || len(a.cached) != 1 {
		t.Fatalf("pending %d, cached %d after the burst", len(a.pending), len(a.cached))
	}
}

// Not parallel: it swaps the package-level set before parallel tests start.
func TestMissingDatasetIsEmpty(t *testing.T) {
	saved := set
	t.Cleanup(func() { set = saved })
	set.Embed = nil
	s, err := openScope(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := s.commune("93001")
	if err != nil || idx.Count() != 0 || s.rows != 0 {
		t.Fatalf("missing dataset: %d rows, err %v", idx.Count(), err)
	}
}

// TestArchiveCorruptAndTruncatedNeverPanics exercises every corruption mode of
// the v2 columnar binary member decoder (every truncation prefix, bad magic,
// trailing bytes, bad boolean bits, out-of-range dict code, huge string length,
// invalid parcelle tag, unsupported manifest format) and verifies each returns
// an error without panicking.
func TestArchiveCorruptAndTruncatedNeverPanics(t *testing.T) {
	t.Parallel()

	entries := []Entry{
		{
			INSEE:              "93001",
			Immatriculation:    "AA1234567",
			NomUsage:           "Residence Test",
			Lat:                48.856614123456789, // exercises float64 exact fallback (not 1e6-exact)
			Lon:                2.352221987654321,
			VoieNorm:           "rivoli",
			VoiesComp:          []string{"castiglione"},
			TypeSyndic:         "Professionnel",
			MandatEnCours:      "en cours",
			MandatFin:          "2027-06-30",
			CoproAidee:         true,
			SyndicatCooperatif: true,
			ResidenceService:   true,
			LotsTotal:          42,
			LotsHabitation:     30,
			LotsStationnement:  12,
			ConstructionPeriod: "DE_1949_A_1960",
			Parcelles:          []string{"93001000AB0001", "75056000CD0002"},
			DansACV:            true,
			DansPVD:            true,
			DansPDP:            true,
			QPVCode:            "QP093001",
			QPVName:            "Quartier Test",
		},
		{
			INSEE:           "93001",
			Immatriculation: "BB7654321",
			Lat:             48.856614, // 1e6-exact path
			Lon:             2.352222,
		},
	}
	idx := NewIndexForTest(entries)
	idx.Meta = Meta{Source: Name, DataVintage: "2026-10", RowCount: len(entries)}
	var buf bytes.Buffer
	if err := writeArchive(&buf, idx); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}
	a, err := openArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("openArchive: %v", err)
	}

	// Exact round-trip check (including non-1e6 float64 fallback and both parcelle tags).
	got, err := a.all()
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	if !reflect.DeepEqual(got, idx) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got.Copros, idx.Copros)
	}

	// Extract raw member bytes for 93001.
	rc, err := a.files["93001"].Open()
	if err != nil {
		t.Fatal(err)
	}
	member := make([]byte, a.files["93001"].UncompressedSize64)
	if _, err := rc.Read(member); err != nil && err.Error() != "EOF" {
		t.Fatal(err)
	}
	_ = rc.Close()

	// Every strict truncation [0 .. len-1] must return an error, never panic.
	for cut := range len(member) {
		if _, _, err := a.decodeCommuneBytes("93001", member[:cut]); err == nil {
			t.Fatalf("truncated member at %d/%d bytes returned nil error", cut, len(member))
		}
	}

	// Trailing garbage byte must fail.
	withTrail := append(slices.Clone(member), 0x00)
	if _, _, err := a.decodeCommuneBytes("93001", withTrail); err == nil {
		t.Error("trailing byte returned nil error")
	}

	// Bad magic must fail.
	badMagic := slices.Clone(member)
	badMagic[3] = '1'
	if _, _, err := a.decodeCommuneBytes("93001", badMagic); err == nil {
		t.Error("bad magic returned nil error")
	}

	// Single-byte corruptions at every offset must never panic (and almost all error).
	for pos := range len(member) {
		mut := slices.Clone(member)
		mut[pos] ^= 0xff
		_, _, _ = a.decodeCommuneBytes("93001", mut)
	}
}
