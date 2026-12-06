package main

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/sources/iris"
)

// inputTokenPresent is the canonical input vocabulary: one predicate per
// token an inputClause may reference. The catalog test validates every
// descriptor clause against this map, so `query --explain` reasons over
// structure — no prose parsing, no silently-unmatched requirement.
var inputTokenPresent = map[string]func(gazetteer.Listing) bool{
	"Listing.IRIS":  func(l gazetteer.Listing) bool { return l.IRIS != "" },
	"lat/lon":       func(l gazetteer.Listing) bool { _, _, ok := l.Coords(); return ok },
	"INSEE":         func(l gazetteer.Listing) bool { return l.INSEE != "" },
	"zip":           func(l gazetteer.Listing) bool { return l.Zip != "" },
	"surface":       func(l gazetteer.Listing) bool { return l.SurfaceM2 != nil },
	"rooms":         func(l gazetteer.Listing) bool { return l.Rooms != nil },
	"property_type": func(l gazetteer.Listing) bool { return l.PropertyType != "" },
	"address":       func(l gazetteer.Listing) bool { return l.Address != "" },
}

// printDiagnosis explains, per source, why it did or didn't return data —
// cross-referencing each non-OK source's required inputs (from the catalog)
// against what the normalised Listing actually carries. This is the troubleshoot
// path: it distinguishes "you forgot an input" from "no data for this address".
func printDiagnosis(w io.Writer, d gazetteer.Dossier) {
	l := d.Listing

	fmt.Fprintln(w, "Listing (after normalisation):")
	for _, c := range listingFields(l) {
		fmt.Fprintf(w, "  %-16s %s\n", c.label+":", c.value)
	}
	fmt.Fprintln(w)

	names := make([]string, 0, len(d.Results))
	for name := range d.Results {
		names = append(names, name)
	}
	sort.Strings(names)

	var ok, empty, skipped, failed int
	fmt.Fprintln(w, "Per-source diagnosis:")
	for _, name := range names {
		r := d.Results[name]
		switch {
		case isOKWithData(r):
			ok++
			continue // only explain the ones that produced nothing
		case r.IsEmpty() || r.Status == gazetteer.StatusOKEmpty:
			empty++
			fmt.Fprintf(w, "  %-18s empty   — %s\n", name, emptyVerdict(name, l))
		case r.Status == gazetteer.StatusSkippedPrereq:
			skipped++
			reason := string(r.Status)
			if r.Err != nil {
				reason = truncate(unwrap(r.Err.Error()), 120)
			}
			fmt.Fprintf(w, "  %-18s %-7s — %s\n", name, abbreviateStatus(r.Status), reason)
		default:
			failed++
			reason := string(r.Status)
			if r.Err != nil {
				reason = truncate(unwrap(r.Err.Error()), 120)
			}
			fmt.Fprintf(w, "  %-18s %-7s — %s\n", name, abbreviateStatus(r.Status), reason)
		}
	}
	fmt.Fprintf(w, "\n%d source(s) returned data, %d empty, %d skipped, %d failed.\n", ok, empty, skipped, failed)
}

// emptyVerdict produces the one-line cause for an empty source: missing
// required inputs, insufficient coordinate precision, or "inputs present ->
// no data for this address".
func emptyVerdict(name string, l gazetteer.Listing) string {
	desc, ok := sourceDescriptors[name]
	if !ok {
		return "no data for this address"
	}
	missing := missingInputs(desc.Inputs, l)
	if len(missing) > 0 {
		msg := fmt.Sprintf("Listing is missing %s, which this source needs (inputs: %v)", strings.Join(missing, " + "), desc.Inputs)
		if slices.Contains(missing, "Listing.IRIS") && l.CoordPrecision.CoarserThan(iris.MinCoordPrecision) {
			msg += fmt.Sprintf("; IRIS resolution requires coordinates at %s precision or finer (got %s)", iris.MinCoordPrecision, l.CoordPrecision)
		}
		return msg
	}
	if desc.MinCoordPrecision != "" && l.CoordPrecision.CoarserThan(desc.MinCoordPrecision) {
		return fmt.Sprintf("coordinates are %s, coarser than this source's %s floor", l.CoordPrecision, desc.MinCoordPrecision)
	}
	cov := desc.Coverage
	if cov == "" {
		cov = "see catalog"
	}
	return fmt.Sprintf("inputs present → no data for this address (coverage: %s)", cov)
}

// missingInputs returns the required clauses the Listing does not satisfy.
// A clause is satisfied when any of its AnyOf tokens is present; Optional
// clauses never gate (a missing "surface (for €-total)" is not a cause of
// emptiness).
func missingInputs(inputs []inputClause, l gazetteer.Listing) []string {
	var missing []string
	for _, c := range inputs {
		if c.Optional {
			continue
		}
		satisfied := false
		for _, tok := range c.AnyOf {
			if has, ok := inputTokenPresent[tok]; ok && has(l) {
				satisfied = true
				break
			}
		}
		if !satisfied {
			missing = append(missing, strings.Join(c.AnyOf, "/"))
		}
	}
	return dedupeStrings(missing)
}

// isOKWithData reports a source that ran and produced a non-empty Result.
func isOKWithData(r gazetteer.Result) bool {
	switch r.Status {
	case gazetteer.StatusOK, "":
		return !r.IsEmpty()
	default:
		return false
	}
}

type labelValue struct{ label, value string }

// listingFields renders the canonical Listing fields (present value or "—") in
// the order the diagnosis reasons about them.
func listingFields(l gazetteer.Listing) []labelValue {
	latlon := "—"
	if lat, lon, ok := l.Coords(); ok {
		latlon = fmt.Sprintf("%.5f,%.5f", lat, lon)
	}
	score := "—"
	if l.GeocodeScore > 0 {
		score = fmt.Sprintf("%.2f", l.GeocodeScore)
	}
	return []labelValue{
		{"address", orDash(l.Address)},
		{"INSEE", orDash(l.INSEE)},
		{"lat/lon", latlon},
		{"coord_precision", orDash(string(l.CoordPrecision))},
		{"geocode_score", score},
		{"Listing.IRIS", orDash(l.IRIS)},
		{"surface", orDashF(l.SurfaceM2)},
		{"rooms", orDashI(l.Rooms)},
		{"property_type", orDash(string(l.PropertyType))},
	}
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func orDashF(f *float64) string {
	if f == nil {
		return "—"
	}
	return fmt.Sprintf("%g", *f)
}

func orDashI(i *int) string {
	if i == nil {
		return "—"
	}
	return fmt.Sprintf("%d", *i)
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
