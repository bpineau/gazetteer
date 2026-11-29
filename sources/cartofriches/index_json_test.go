package cartofriches

import (
	"encoding/json"
	"testing"
)

func TestIndexJSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := NewIndex(Meta{RowCountSites: 3}, map[string]Entry{"59350": {
		Label: "Lille", SiteCount: 3, ByType: map[string]int{"autre": 3}, TotalSurfaceM2: 1200,
	}})
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Index
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	e, ok := out.Lookup("59350")
	if out.Count() != 1 || !ok || e.Label != "Lille" || e.SiteCount != 3 || e.ByType["autre"] != 3 ||
		e.ByStatus != nil || e.TotalSurfaceM2 != 1200 || out.Meta.RowCountSites != 3 {
		t.Fatalf("round trip lost data: count %d, %+v, %v (json %s)", out.Count(), e, ok, b)
	}
}
