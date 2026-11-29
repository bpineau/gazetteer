package bpe

import (
	"encoding/json"
	"testing"
)

func TestIndexJSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := NewIndex(Meta{ReferenceDate: "2024-01-01"}, map[string]map[Bucket]int{"10001": {BucketPharmacie: 2}})
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Index
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	c, ok := out.Lookup("10001")
	if out.Count() != 1 || !ok || c[BucketPharmacie] != 2 || out.Meta.ReferenceDate != "2024-01-01" {
		t.Fatalf("round trip lost the commune: count %d, %v, %v (json %s)", out.Count(), c, ok, b)
	}
}
