package gpe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/bpineau/gazetteer/dataset"
	"github.com/bpineau/gazetteer/helpers/frnorm"
)

// rawName is the datadir filename for the upstream raw input.
const rawName = "gpe_stations.raw.json"

// rawURL is the official Île-de-France Mobilités planned-stops dataset
// (projets_arrets_idf), exported as JSON (WGS84). The former smartidf SGP
// endpoint retired (HTTP 404); IDFM maintains all planned IDF transit projects
// here, from which we extract future Grand Paris Express metro lines 15-18.
const rawURL = "https://data.iledefrance-mobilites.fr/api/explore/v2.1/catalog/datasets/projets_arrets_idf/exports/json?limit=-1"

const metaSource = "data.iledefrance-mobilites.fr - projets_arrets_idf (Grand Paris Express lines 15/16/17/18)"

const metaNote = "Future Grand Paris Express stations (lines 15 / 16 / 17 / 18; opened line 14 extensions are served by osm_transit). " +
	"line = sorted line labels (a single line, or several joined by '/' at an interchange). No opening year: " +
	"the calendar shifts and one line label spans sections opening years apart."

// minExpectedStations gates validation against an upstream schema change or
// truncated export (lines 15-18 carry 60 stations).
const minExpectedStations = 50

// idfmRecord is the subset of the IDFM projets_arrets_idf export we consume.
type idfmRecord struct {
	NomArret string `json:"nom_arret"`
	Mode     string `json:"mode"`
	Indice   string `json:"indice"`
	GeoPt    struct {
		Lon float64 `json:"lon"`
		Lat float64 `json:"lat"`
	} `json:"geo_point_2d"`
}

func isGPEMetroLine(mode, indice string) (string, bool) {
	m := strings.ToLower(strings.TrimSpace(frnorm.StripAccents(mode)))
	if m != "metro" {
		return "", false
	}
	switch strings.TrimSpace(indice) {
	case "15", "16", "17", "18":
		return "L" + strings.TrimSpace(indice), true
	default:
		return "", false
	}
}

func stationSlug(name string) string {
	s := strings.ToLower(frnorm.StripAccents(name))
	var b strings.Builder
	prevDash := true
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// transform rebuilds the processed GPE catalog from the upstream IDFM export:
// it keeps future GPE metro lines (15, 16, 17, 18) with a name and valid
// coordinates, merges per-line interchange rows into a single station with
// sorted "/" line labels and averaged coordinates, and writes a code-sorted
// JSON catalog.
func transform(_ context.Context, raw dataset.RawSet, dst io.Writer) error {
	rc, err := raw.Open(rawName)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	body, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("gpe: read raw: %w", err)
	}
	var recs []idfmRecord
	if err := json.Unmarshal(body, &recs); err != nil {
		return fmt.Errorf("gpe: parse raw json: %w", err)
	}

	type acc struct {
		name   string
		lines  map[string]struct{}
		latSum float64
		lonSum float64
		n      int
	}
	byCode := make(map[string]*acc)
	for _, r := range recs {
		line, ok := isGPEMetroLine(r.Mode, r.Indice)
		if !ok {
			continue
		}
		name := strings.TrimSpace(r.NomArret)
		// Drop records with no name or the null-island (0,0) sentinel.
		if name == "" || (r.GeoPt.Lat == 0 && r.GeoPt.Lon == 0) {
			continue
		}
		code := stationSlug(name)
		if code == "" {
			continue
		}
		a := byCode[code]
		if a == nil {
			a = &acc{name: name, lines: make(map[string]struct{})}
			byCode[code] = a
		} else if name < a.name {
			a.name = name
		}
		a.lines[line] = struct{}{}
		a.latSum += r.GeoPt.Lat
		a.lonSum += r.GeoPt.Lon
		a.n++
	}

	idx := Index{
		Meta: Meta{
			Source:       metaSource,
			Note:         metaNote,
			DownloadedAt: time.Now().UTC().Format("2006-01-02"),
		},
		Stations: make([]stationRec, 0, len(byCode)),
	}
	for code, a := range byCode {
		lines := make([]string, 0, len(a.lines))
		for l := range a.lines {
			lines = append(lines, l)
		}
		slices.Sort(lines)
		idx.Stations = append(idx.Stations, stationRec{
			Code: code,
			Name: a.name,
			Line: strings.Join(lines, "/"),
			Lat:  a.latSum / float64(a.n),
			Lon:  a.lonSum / float64(a.n),
		})
	}
	if len(idx.Stations) == 0 {
		return errors.New("gpe: transform produced no stations")
	}
	sortStations(idx.Stations)
	idx.Meta.StationCount = len(idx.Stations)

	enc := json.NewEncoder(dst)
	enc.SetIndent("", " ")
	return enc.Encode(idx)
}

// validate gates publication: the rebuilt catalog must parse and carry at
// least minExpectedStations stations.
func validate(r io.Reader) error {
	idx, err := parseIndex(r)
	if err != nil {
		return err
	}
	if idx.Count() < minExpectedStations {
		return fmt.Errorf("gpe: validated catalog has only %d stations (min %d)", idx.Count(), minExpectedStations)
	}
	return nil
}
