package dataset

import (
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unsafe"
)

// InPlace is a Set.Embed filesystem holding one artifact that the Source
// embedded with go:embed into a string variable. ReadString then returns
// that string itself, so a Source reading its data in place (see
// helpers/fixtab) copies nothing, while Open serves the same bytes to the
// rest of the pipeline.
type InPlace struct {
	// Name is the artifact's file name, Set.Processed.Name.
	Name string
	// Data is the embedded artifact.
	Data string
}

// Open implements fs.FS for the single file data/<Name>.
func (f InPlace) Open(name string) (fs.File, error) {
	if name != path.Join(embedDataDir, f.Name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &inPlaceFile{Reader: strings.NewReader(f.Data), name: f.Name, size: int64(len(f.Data))}, nil
}

type inPlaceFile struct {
	*strings.Reader
	name string
	size int64
}

func (f *inPlaceFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *inPlaceFile) Close() error               { return nil }
func (f *inPlaceFile) Name() string               { return f.name }
func (f *inPlaceFile) Size() int64                { return f.size }
func (f *inPlaceFile) Mode() fs.FileMode          { return 0o444 }
func (f *inPlaceFile) ModTime() time.Time         { return time.Time{} }
func (f *inPlaceFile) IsDir() bool                { return false }
func (f *inPlaceFile) Sys() any                   { return nil }

// ReadString returns the whole processed artifact, resolved like Open. The
// embedded copy of an InPlace Set comes back without copying; a datadir copy
// is read into memory once.
func (s Set) ReadString(dir string) (string, error) {
	origin, err := s.Resolve(dir)
	if err != nil {
		return "", err
	}
	if origin == OriginDatadir {
		if b, err := os.ReadFile(filepath.Join(dir, s.Processed.Name)); err == nil { //nolint:gosec // datadir-joined clean basename
			// b is never written again, so the string can share it.
			return unsafe.String(unsafe.SliceData(b), len(b)), nil
		}
	}
	if f, ok := s.Embed.(InPlace); ok && f.Name == s.Processed.Name {
		return f.Data, nil
	}
	rc, err := s.Open(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	return unsafe.String(unsafe.SliceData(b), len(b)), nil
}
