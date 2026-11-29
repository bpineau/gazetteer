package encadrement

import "testing"

// TestLyonLoadsOnFirstLookup pins that an Index reads the Lyon / Villeurbanne
// artifact only when a Lyon lookup needs it, and that the embedded one parses.
func TestLyonLoadsOnFirstLookup(t *testing.T) {
	idx, err := parseAll("")
	if err != nil {
		t.Fatal(err)
	}
	if idx.lyon.byIRIS != nil {
		t.Fatal("Lyon entries read before any Lyon lookup")
	}
	if idx.CountLyon() == 0 {
		t.Fatal("no Lyon entry")
	}
	if err := idx.lyon.get().err; err != nil {
		t.Fatalf("embedded Lyon artifact: %v", err)
	}
}
