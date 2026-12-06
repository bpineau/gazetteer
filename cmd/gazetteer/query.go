package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/bpineau/gazetteer/gazetteer"
	"github.com/bpineau/gazetteer/helpers/proptype"
)

// runQuery implements `gazetteer query [--source ...] [--json] [--verbose]
// [--explain] <addr>`. Normalises the address, fires the selected
// Sources in parallel via the gazetteer Client, then prints either a
// per-source human summary, the full Dossier as JSON (--json), or a
// per-source why-empty/why-failed diagnosis (--explain).
func runQuery(ctx context.Context, args []string, w streams) error {
	q, err := parseQueryFlags("query", args, w)
	if err != nil {
		return err
	}
	dossier, err := executeQuery(ctx, q, w)
	if err != nil {
		return err
	}

	if q.jsonOut {
		enc := json.NewEncoder(w.out)
		enc.SetIndent("", "  ")
		return enc.Encode(dossier)
	}
	printSourceBlock(w.out, dossier, q.explain)
	return nil
}

// printSourceBlock renders the per-source half of the human output shared by
// `query` and `appraise`: the why-nothing diagnosis when --explain is set,
// the one-line-per-source summary otherwise. Both sub-commands collect the
// same Dossier, so both answer "why is this thin?" the same way; keeping the
// choice here is what stops one of them from silently ignoring the flag.
func printSourceBlock(out io.Writer, d gazetteer.Dossier, explain bool) {
	if explain {
		printDiagnosis(out, d)
		return
	}
	printDossierSummary(out, d)
}

// queryFlags is the shared flag bundle for `query` and `appraise`.
// Both sub-commands take the same set; `appraise` adds the appraisal
// synthesis on top of the same collect pipeline.
type queryFlags struct {
	common       commonFlags
	sources      string
	propertyType string        // "apartment" (default) | "house" | "land" | "commercial"
	surface      float64       // m²; 0 ⇒ unset
	rooms        int           // 0 ⇒ unset
	buildYear    int           // construction year; 0 ⇒ unset
	timeout      time.Duration // overall budget for the Collect; 0 ⇒ no deadline
	jsonOut      bool
	explain      bool   // diagnose per-source why-empty/why-failed (query + appraise)
	profile      string // ZoneScore weight preset (appraise only here; compare registers its own)
	addr         string
}

// cmdAppraise is the sub-command name `appraise` hands parseQueryFlags. It
// is the only user of the shared flag set that computes a ZoneScore, hence
// the only one that registers --profile (see parseQueryFlags).
const cmdAppraise = "appraise"

// parseQueryFlags wires the shared flag set used by `query` and
// `appraise`. The first arg is the sub-command name (for the Usage
// banner, and to gate the sub-command-specific flags); the rest are the
// user's argv.
func parseQueryFlags(cmd string, args []string, w streams) (*queryFlags, error) {
	var q queryFlags
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(w.err)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(),
			"Usage: gazetteer %s [--property-type apartment|house|land|commercial] [--surface m²] [--rooms N] [--build-year YYYY] [--source dvf,osm_transit,...] [--json] [--verbose] <addr>\n", cmd)
		fmt.Fprintln(fs.Output())
		fmt.Fprintf(fs.Output(), "Available sources: %s\n", strings.Join(allSourceNames(), ", "))
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}
	q.common.registerVerbose(fs)
	fs.StringVar(&q.sources, "source", "", "Comma-separated source names (default: all sources except opt-in ones like bdnb). See list above.")
	fs.StringVar(&q.propertyType, "property-type", "apartment",
		"Property type: apartment | house | land | commercial. Drives source eligibility (DVF, encadrement, …).")
	fs.Float64Var(&q.surface, "surface", 0,
		"Habitable surface in m² (e.g. 45). Required by DVF, taxe-foncière, encadrement for a meaningful answer.")
	fs.IntVar(&q.rooms, "rooms", 0,
		"Room count (1, 2, 3…). Required by carteloyers / encadrement / locservice for a typed rent reference.")
	fs.IntVar(&q.buildYear, "build-year", 0,
		"Construction year of the building (e.g. 1930). Selects the époque cell of the encadrement grille; without it the cap spans every construction period.")
	fs.DurationVar(&q.timeout, "timeout", 30*time.Second,
		"Overall budget for the Collect (deadline propagated via ctx). Slow Sources past this point return ctx.DeadlineExceeded → StatusFailedTransient. 0 disables the deadline.")
	fs.BoolVar(&q.jsonOut, "json", false, "Emit the full Dossier as indented JSON")
	fs.BoolVar(&q.explain, "explain", false, "Diagnose per source WHY it returned nothing (missing input vs no data for this address)")
	// --profile only feeds the ZoneScore weights, and `query` computes no
	// score: registering it there advertised a flag runQuery never reads and
	// swallowed an invalid preset name in silence. `compare` scores too, but
	// builds its own flag set (parseCompareFlags) and registers it itself.
	if cmd == cmdAppraise {
		fs.StringVar(&q.profile, "profile", "",
			"ZoneScore weight preset: yield (default) | balanced | patrimoine | transport.")
	}
	positional, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, errUsage
	}
	addr, err := parsePositional(fs, positional, "<addr>")
	if err != nil {
		return nil, err
	}
	q.addr = addr
	return &q, nil
}

// parsePropertyType maps the --property-type flag onto the
// gazetteer.PropertyType enum. Empty string defaults to apartment
// (the most common rental-investor case). Alias resolution
// ("appartement", "studio", "maison", "local", …) is delegated to
// helpers/proptype - the single source of truth for property-type
// normalization - so the CLI never drifts from the sources (dvf, …)
// that gate on the same canonical values. Unknown values, and
// canonical types the Listing enum has no equivalent for (parking,
// cave, …), are rejected so the user doesn't silently get an
// unfiltered run.
func parsePropertyType(s string) (gazetteer.PropertyType, error) {
	if strings.TrimSpace(s) == "" {
		return gazetteer.PropertyApartment, nil
	}
	if pt, ok := proptype.ToListingType(s); ok {
		return pt, nil
	}
	return "", fmt.Errorf("unknown --property-type %q (want apartment | house | land | commercial)", s)
}

// executeQuery is the shared collect pipeline used by `query` and
// `appraise`. Returns the populated Dossier; sub-commands choose how
// to render it.
func executeQuery(ctx context.Context, q *queryFlags, w streams) (gazetteer.Dossier, error) {
	logger := q.common.setupLogger(w.err)

	deps, err := newRuntimeDeps()
	if err != nil {
		return gazetteer.Dossier{}, fmt.Errorf("setup: %w", err)
	}

	selected := splitCSV(q.sources)
	sources, err := resolveSources(deps, selected)
	if err != nil {
		return gazetteer.Dossier{}, err
	}

	// Every user input is validated BEFORE the first network call, as
	// `compare` and --profile already were: a typo'd --property-type used to
	// be reported only after the BAN round-trip, and a failing normalize hid
	// it behind an unrelated error.
	pt, err := parsePropertyType(q.propertyType)
	if err != nil {
		return gazetteer.Dossier{}, err
	}

	listing, err := deps.Normalizer.Normalize(ctx, q.addr)
	if err != nil {
		return gazetteer.Dossier{}, fmt.Errorf("normalize %q: %w", q.addr, err)
	}

	// Layer the user-supplied property attributes on top of the
	// normalised Listing so sources that gate on them (DVF, encadrement,
	// taxefonciere, carteloyers, locservice, …) can produce a useful
	// answer.
	q.applyPropertyInputs(&listing, pt)

	builder := gazetteer.NewBuilder().
		WithHTTPClient(deps.HTTP.HTTPClient()).
		WithLogger(logger)
	for _, s := range sources {
		builder = builder.With(s)
	}
	client, err := builder.Build()
	if err != nil {
		return gazetteer.Dossier{}, fmt.Errorf("build gazetteer client: %w", err)
	}

	if q.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, q.timeout)
		defer cancel()
	}
	return client.Collect(ctx, listing), nil
}

// splitCSV splits a comma-separated list and trims whitespace around
// each element. Returns nil for an empty / whitespace input so callers
// can rely on len(out) == 0 to mean "use defaults".
func splitCSV(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// printDossierSummary renders the Listing context and one block per
// Source: a header line (name, version, status, one-line headline
// extracted by the source-specific renderer) plus any extra detail
// lines (indented). Sources are printed in sorted name order for
// stable, diff-friendly output.
func printDossierSummary(out io.Writer, d gazetteer.Dossier) {
	fmt.Fprintln(out, "listing:")
	if l := d.Listing; l.Address != "" {
		fmt.Fprintf(out, "  address    %s\n", l.Address)
	}
	if d.Listing.City != "" {
		fmt.Fprintf(out, "  city       %s\n", d.Listing.City)
	}
	if d.Listing.Zip != "" {
		fmt.Fprintf(out, "  postcode   %s\n", d.Listing.Zip)
	}
	if d.Listing.INSEE != "" {
		fmt.Fprintf(out, "  insee      %s\n", d.Listing.INSEE)
	}
	if d.Listing.IRIS != "" {
		fmt.Fprintf(out, "  iris       %s\n", d.Listing.IRIS)
	}
	if lat, lon, ok := d.Listing.Coords(); ok {
		fmt.Fprintf(out, "  lat,lon    %.6f,%.6f\n", lat, lon)
	}
	if d.Listing.CoordPrecision != "" {
		fmt.Fprintf(out, "  precision  %s\n", d.Listing.CoordPrecision)
	}
	if d.Listing.GeocodeScore > 0 {
		fmt.Fprintf(out, "  score      %.2f\n", d.Listing.GeocodeScore)
	}
	if d.Listing.PropertyType != "" {
		fmt.Fprintf(out, "  type       %s\n", d.Listing.PropertyType)
	}
	if d.Listing.SurfaceM2 != nil {
		fmt.Fprintf(out, "  surface    %.0f m²\n", *d.Listing.SurfaceM2)
	}
	if d.Listing.Rooms != nil {
		fmt.Fprintf(out, "  rooms      %d\n", *d.Listing.Rooms)
	}
	if d.Listing.BuildYear != nil {
		fmt.Fprintf(out, "  built      %d\n", *d.Listing.BuildYear)
	}
	fmt.Fprintln(out)

	fmt.Fprintln(out, "results:")
	names := make([]string, 0, len(d.Results))
	for n := range d.Results {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r := d.Results[n]
		headline, extra := summariseResult(n, r)
		fmt.Fprintf(out, "  %-14s v%d  %-9s  %s\n",
			n, r.Version, abbreviateStatus(r.Status), headline)
		for _, line := range extra {
			fmt.Fprintf(out, "                          %s\n", line)
		}
	}

	// Surface the opt-in Sources the default run does not exercise so
	// the operator sees what's NOT in the table rather than wondering
	// why osm_transit / bdnb are missing.
	if optedOut := optedOutSources(d); len(optedOut) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintf(out, "opt-in (skipped by default; pass via --source): %s\n",
			strings.Join(optedOut, ", "))
	}

	if !d.StartedAt.IsZero() && !d.FinishedAt.IsZero() {
		fmt.Fprintln(out)
		fmt.Fprintf(out, "elapsed: %s\n", d.FinishedAt.Sub(d.StartedAt).Round(0))
	}
}

// optedOutSources returns the names of every Source the CLI knows but
// that was NOT exercised in d (i.e. either Default=false in the
// registry or absent from the user-supplied --source list). Stable
// alphabetic order so the footer is diff-friendly.
func optedOutSources(d gazetteer.Dossier) []string {
	have := make(map[string]struct{}, len(d.Results))
	for n := range d.Results {
		have[n] = struct{}{}
	}
	all := allSourceNames()
	var out []string
	for _, n := range all {
		if _, ok := have[n]; !ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// applyPropertyInputs layers the user-supplied property attributes (type,
// surface, rooms, construction year) on a normalised Listing. query,
// appraise and compare all go through it, so one property reads the same
// through the three commands.
func (q *queryFlags) applyPropertyInputs(l *gazetteer.Listing, pt gazetteer.PropertyType) {
	l.PropertyType = pt
	if q.surface > 0 {
		s := q.surface
		l.SurfaceM2 = &s
	}
	if q.rooms > 0 {
		r := q.rooms
		l.Rooms = &r
	}
	if q.buildYear > 0 {
		y := q.buildYear
		l.BuildYear = &y
	}
}
