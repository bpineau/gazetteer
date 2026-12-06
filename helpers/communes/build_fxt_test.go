package communes

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRebuildFxt regenerates data/france.fxt and data/insee_cp.fxt from raw
// CSVs when UPDATE_COMMUNES_FXT_DIR points at a directory containing
// france.csv and insee_cp.csv. Normal `go test` skips it.
//
// Usage:
//
//	UPDATE_COMMUNES_FXT_DIR=/path/to/csvs go test ./helpers/communes -run TestRebuildFxt
func TestRebuildFxt(t *testing.T) {
	srcDir := os.Getenv("UPDATE_COMMUNES_FXT_DIR")
	if srcDir == "" {
		t.Skip("set UPDATE_COMMUNES_FXT_DIR to rebuild data/*.fxt from france.csv and insee_cp.csv")
	}
	for _, spec := range []struct {
		src, dst string
		encode   func(*os.File, *os.File) error
	}{
		{
			src: filepath.Join(srcDir, "france.csv"),
			dst: filepath.Join("data", "france.fxt"),
			encode: func(in, out *os.File) error {
				return encodeFranceCSV(in, out)
			},
		},
		{
			src: filepath.Join(srcDir, "insee_cp.csv"),
			dst: filepath.Join("data", "insee_cp.fxt"),
			encode: func(in, out *os.File) error {
				return encodeInseeCPCSV(in, out)
			},
		},
	} {
		in, err := os.Open(spec.src)
		if err != nil {
			t.Fatalf("open %s: %v", spec.src, err)
		}
		out, err := os.Create(spec.dst)
		if err != nil {
			_ = in.Close()
			t.Fatalf("create %s: %v", spec.dst, err)
		}
		err = spec.encode(in, out)
		_ = in.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatalf("encode %s -> %s: %v", spec.src, spec.dst, err)
		}
	}
}
