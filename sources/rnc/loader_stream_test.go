package rnc

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/gazetteer"
)

// gzIndex renders an Index to the gzipped-JSON wire format parseIndexStream
// consumes for legacy datadir files.
func gzIndex(t *testing.T, entries []Entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := dataset.WriteGzJSON(&buf, &Index{
		Meta:   Meta{Source: Name, DataVintage: "2026-01", RowCount: len(entries)},
		Copros: entries,
	}); err != nil {
		t.Fatalf("WriteGzJSON: %v", err)
	}
	return buf.Bytes()
}

// TestParseIndexStream_DeptFilter checks that a dept-filtered decode keeps only
// the matching departments (75, 93) and drops the rest (13, 69), while the
// national decode (nil filter) keeps everything.
func TestParseIndexStream_DeptFilter(t *testing.T) {
	t.Parallel()
	entries := []Entry{
		{Immatriculation: "AA1", INSEE: "75056", TypeSyndic: "Professionnel"},
		{Immatriculation: "BB2", INSEE: "93048", TypeSyndic: "Professionnel"},
		{Immatriculation: "CC3", INSEE: "13055", TypeSyndic: "Bénévole"},
		{Immatriculation: "DD4", INSEE: "69123", TypeSyndic: "Bénévole"},
	}
	raw := gzIndex(t, entries)

	nat, err := parseIndexStream(bytes.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("national parse: %v", err)
	}
	if nat.Count() != 4 {
		t.Errorf("national Count = %d, want 4", nat.Count())
	}

	idf, err := parseIndexStream(bytes.NewReader(raw), []string{"75", "93"})
	if err != nil {
		t.Fatalf("filtered parse: %v", err)
	}
	if idf.Count() != 2 {
		t.Fatalf("filtered Count = %d, want 2 (only 75, 93)", idf.Count())
	}
	for _, insee := range []string{"13055", "69123"} {
		if len(idf.ByInsee[insee]) != 0 {
			t.Errorf("out-of-scope INSEE %s survived the filter", insee)
		}
	}
	for _, insee := range []string{"75056", "93048"} {
		if len(idf.ByInsee[insee]) != 1 {
			t.Errorf("in-scope INSEE %s missing from filtered index", insee)
		}
	}
}

func TestParseIndexStream_CorruptGzipCRCAndSkipErrorPrefix(t *testing.T) {
	t.Parallel()
	// 1) Corrupt gzip CRC32 trailer must be rejected after JSON decode.
	raw := gzIndex(t, []Entry{{Immatriculation: "AA1", INSEE: "75056"}})
	corrupt := append([]byte(nil), raw...)
	corrupt[len(corrupt)-5] ^= 0xff
	if _, err := parseIndexStream(bytes.NewReader(corrupt), nil); err == nil {
		t.Fatal("parseIndexStream accepted corrupt gzip CRC trailer")
	}

	// 2) Unknown top-level field with malformed value must report "rnc: skip <key>".
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(`{"extra": bad}`))
	_ = zw.Close()
	_, err := parseIndexStream(bytes.NewReader(buf.Bytes()), nil)
	if err == nil {
		t.Fatal("expected parse error on malformed unknown field")
	}
	if !strings.HasPrefix(err.Error(), "rnc: skip extra:") {
		t.Errorf("err = %q, want prefix %q", err.Error(), "rnc: skip extra:")
	}
}

// TestSource_OutOfScope_GracefulEmpty checks that a lookup for an address whose
// department was filtered out returns an empty result, never an error.
func TestSource_OutOfScope_GracefulEmpty(t *testing.T) {
	t.Parallel()
	// An IDF-scoped index (Paris only); the source queries it via the stub.
	idx := NewIndexForTest([]Entry{
		{Immatriculation: "AA1", INSEE: "75056", VoieNorm: "rue de rivoli"},
	})
	s := NewSource(Options{Index: idx})

	// An address in Marseille (13) — out of the loaded scope.
	res, err := s.QueryResult(context.Background(), gazetteer.Listing{INSEE: "13055", Address: "1 rue de la République, Marseille"})
	if err != nil {
		t.Fatalf("out-of-scope query errored (must be graceful empty): %v", err)
	}
	if !res.IsEmpty() {
		t.Errorf("out-of-scope query returned data (%+v), want IsEmpty", res)
	}
}

// TestMemoryFootprint_CommuneQuery guards the point of the commune archive: a
// query against the embedded national registry decodes one commune, not the
// 650k-row index (which held hundreds of MB resident). Other tests in this
// package call Load, whose full index stays reachable through a package
// global, so the heap is read in a fresh child process of the test binary.
func TestMemoryFootprint_CommuneQuery(t *testing.T) {
	if os.Getenv("RNC_MEM_CHILD") == "" {
		t.Parallel()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMemoryFootprint_CommuneQuery$", "-test.v")
		cmd.Env = append(os.Environ(), "RNC_MEM_CHILD=1")
		out, err := cmd.CombinedOutput()
		t.Logf("child:\n%s", out)
		if err != nil {
			t.Fatalf("child process: %v", err)
		}
		return
	}
	const maxHeap = 64 << 20
	for _, depts := range [][]string{nil, {"75", "77", "78", "91", "92", "93", "94", "95"}} {
		s, err := openScope("", depts)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := s.commune("75110")
		if err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		t.Logf("scope %v: %d rows, %d in commune, process heap %.1f MiB", depts, s.rows, idx.Count(), float64(m.HeapAlloc)/(1<<20))
		if idx.Count() == 0 || m.HeapAlloc > maxHeap {
			t.Errorf("scope %v: %d candidates, heap %d B (max %d)", depts, idx.Count(), m.HeapAlloc, maxHeap)
		}
	}
}
