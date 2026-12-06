package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEmbedTargetPath_AllEmbeddedDatasetsExist verifies that every dataset with
// an embedded snapshot resolves via embedTargetPath to an actual file under
// sources/<pkg>/data/ (including osm_transit -> sources/osm/data/).
func TestEmbedTargetPath_AllEmbeddedDatasetsExist(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatalf("moduleRoot: %v", err)
	}
	deps, err := newRuntimeDeps()
	if err != nil {
		t.Fatalf("newRuntimeDeps: %v", err)
	}
	bySource, names := collectDatasetSources(deps)
	checked := 0
	for _, name := range names {
		for _, set := range bySource[name] {
			if set.Embed == nil {
				continue // download-only set
			}
			got := embedTargetPath(root, set.Source, set.Processed.Name)
			if _, err := os.Stat(got); err != nil {
				t.Errorf("source %q (%s): embedTargetPath = %q does not exist: %v",
					set.Source, set.Processed.Name, got, err)
			}
			checked++
		}
	}
	if checked < 20 {
		t.Fatalf("checked only %d embedded datasets, expected >= 20", checked)
	}

	// Specifically pin osm_transit even in an empty synthetic root.
	tmp := t.TempDir()
	want := filepath.Join(tmp, "sources", "osm", "data", "osm_transit_stations.fxt")
	if got := embedTargetPath(tmp, "osm_transit", "osm_transit_stations.fxt"); got != want {
		t.Errorf("embedTargetPath(osm_transit) = %q, want %q", got, want)
	}
}
