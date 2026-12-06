package lint

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// forbiddenRunes are the typographic dashes and curly quotes banned across the
// repository (AGENTS.md rule 8). When a Go test or parser intentionally matches
// one of these characters in upstream input, spell it with a Go escape
// (\u2014, \u2019, ...) rather than a literal Unicode rune.
var forbiddenRunes = map[rune]string{
	'\u2014': "em-dash (U+2014)",
	'\u2013': "en-dash (U+2013)",
	'\u2018': "left single curly quote (U+2018)",
	'\u2019': "right single curly quote (U+2019)",
	'\u201c': "left double curly quote (U+201C)",
	'\u201d': "right double curly quote (U+201D)",
}

func TestNoTypographicPunctuation(t *testing.T) {
	t.Parallel()

	root := moduleRoot(t)
	var offenders []string

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "bin", "testdata", "scratch":
				return fs.SkipDir
			case "data":
				if strings.HasPrefix(slashRel, "sources/") || strings.HasPrefix(slashRel, "helpers/") {
					return fs.SkipDir
				}
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !isCheckedFile(slashRel, d.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for lineNo, line := range bytes.Split(data, []byte("\n")) {
			for _, r := range string(line) {
				if desc, bad := forbiddenRunes[r]; bad {
					offenders = append(offenders, slashRel+":"+strconv.Itoa(lineNo+1)+": "+desc)
					break
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(offenders) > 0 {
		t.Errorf("found %d lines with forbidden typographic punctuation (use plain ASCII or \\uXXXX escapes):\n%s",
			len(offenders), strings.Join(offenders, "\n"))
	}
}

func isCheckedFile(slashRel, name string) bool {
	if name == "Makefile" || name == ".gitignore" ||
		strings.HasPrefix(slashRel, ".githooks/") ||
		strings.HasPrefix(slashRel, ".github/") {
		return true
	}
	switch filepath.Ext(name) {
	case ".go", ".md", ".json", ".yml", ".yaml":
		return true
	default:
		return false
	}
}
