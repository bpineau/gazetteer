// Package iriscrosswalk maps post-merger 9-digit IRIS codes to their
// geometrically identical pre-merger codes (1-to-1 only), so IRIS-keyed
// datasets published on an earlier INSEE geography vintage (filoiris, logiris)
// keep serving merged communes without coverage regressions.
package iriscrosswalk

// legacy maps a current 9-digit IRIS code to its pre-merger 9-digit IRIS code.
// Only verified 1-to-1 geometric identities (>= 99.8% mutual polygon overlap)
// belong here; redrawn IRISes that split or recombine polygons (such as Cesson
// 770670104..770670107) are deliberately excluded.
var legacy = map[string]string{
	// 2025-01-01 merger of Pierrefitte-sur-Seine (93059) into Saint-Denis (93066).
	// Verified 99.8%-100.0% mutual polygon overlap across all 9 IRISes.
	"930661601": "930590101", // Nord Pierrefitte-sur-Seine
	"930661602": "930590102", // Maroc
	"930661603": "930590103", // Gare Pierrefitte-sur-Seine
	"930661604": "930590104", // Potier
	"930661605": "930590105", // Centre Ville Pierrefitte-sur-Seine
	"930661606": "930590106", // Butte Pinson
	"930661607": "930590107", // Joncherolles Fauvettes
	"930661608": "930590108", // Sud 1 Pierrefitte-sur-Seine
	"930661609": "930590109", // Sud 2 Pierrefitte-sur-Seine
}

// Legacy returns the pre-merger 9-digit IRIS code for code when a verified
// 1-to-1 crosswalk entry exists.
func Legacy(code string) (string, bool) {
	old, ok := legacy[code]
	return old, ok
}
