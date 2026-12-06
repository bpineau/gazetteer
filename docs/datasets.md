# Datasets: datadir, embedding & refresh

Block-dataset sources (the offline ones - `delinquance`, `carteloyers`,
`taxefonciere`, …) ship a pre-indexed CSV/JSON artifact. The `dataset`
package lets that artifact be **overridden from a data directory** and
**refreshed from upstream**, without rebuilding the library.

## The data directory (datadir)

A single flat directory holding, side by side:

- the **processed** artifact each source loads (also embedded when small);
- the **raw** upstream input(s) it was built from (kept for troubleshooting
  and reprocessing; never embedded);
- a per-source manifest `<source>.manifest.json` (sha256, size, version, URLs).

Resolution order (highest precedence first):

1. an explicit path (`--data-dir`, or `factory.Options.DataDir`);
2. the `GAZETTEER_DATA_DIR` environment variable;
3. the default `os.UserCacheDir()/gazetteer` (e.g. `~/.cache/gazetteer`).

`factory.Options.DataDir = "-"` disables the datadir (embedded-only).

## Read resolution (runtime)

For each artifact, a source loads, in order:

1. the **datadir** copy `<datadir>/<name>`, **iff** its manifest entry records
   the same library `Version()` (a deterministic schema-drift guard) - or iff
   it has no manifest entry at all (a deliberately hand-placed file);
2. otherwise the **embedded** copy;
3. otherwise an **empty** result (a non-embedded dataset that was never
   downloaded degrades gracefully to `StatusOKEmpty`, never a hard failure).

A datadir file produced by a *different* library version is ignored in favour
of the embedded copy. sha256 integrity is checked by `refresh`, not on the
hot read path.

## Embedded tables read in place

Most per-commune and per-IRIS sources ship their processed artifact as a
[`helpers/fixtab`](../helpers/fixtab) table (`*.fxt`) rather than gzipped JSON.
The Source embeds it into a `string` and declares
`Embed: dataset.InPlace{Name: ..., Data: embedded}`; `Lazy.LoadString` (or
`Set.ReadString`) then hands that string to the parser without copying it, and
the Source looks rows up in place. Loading such a source costs no heap and no
decoding, where the same data decoded from JSON would cost a map per row. A
datadir copy of the artifact, when one is selected, is read into memory once.

The artifact is produced by the Source's `Transform` like any other, so
`gazetteer refresh` rebuilds it. Its metadata block is JSON. A table keeps the
exact bits of every float and tells an absent cell from a zero; the Source's
`MarshalJSON` still renders its index in the former JSON shape.

Polygon sources (iris, qpv) store each geometry as a `geoindex.Encoded` Blob
cell with its bounding box: a feature decodes its vertices only for a point
inside that box. nuisances keys its grid cells by bucket and rank, so a
bucket is a key prefix (`Table.Prefix`).

## Refreshing

```
gazetteer refresh [sources...|all] [flags]
  --data-dir DIR      target datadir (default $GAZETTEER_DATA_DIR or ~/.cache/gazetteer)
  --force             re-download raw even if already present
  --go-embed-update   also copy rebuilt artifacts into sources/<name>/data/ for re-commit
  --list              report per-source state (origin, size, refreshable) and exit
```

- `gazetteer refresh --list` shows where each artifact resolves from
  (`datadir` / `embed` / `none`) and whether it is refreshable.
- `gazetteer refresh delinquance` downloads + rebuilds one source into the
  datadir; `gazetteer refresh` (or `all`) does every source.
- `gazetteer refresh --go-embed-update` rebuilds into the datadir **and**
  copies each artifact back into `sources/<name>/data/` so you can re-commit
  the embedded data. It must run inside the module checkout.
- Without `--force`, a raw file already in the datadir is reused only when
  the source's manifest records it as fetched from the URL the Set declares
  now: a new version that moves its raw input to another URL downloads it.
- A batch whose artifacts would share a datadir filename (two processed
  files, a raw and a processed file, a manifest name, or one raw name
  declared from two URLs) is rejected before anything is written.
- Every gzipped JSON artifact is read to its end (`dataset.ReadGzJSON`): a
  corrupt or truncated gzip trailer, or data after the JSON value, is an
  error, never a decoded index. A table is checked whole when it is opened:
  a truncated one, or a string cell pointing past its pool, is an error.

From code, the CLI is a thin mirror of:

```go
report, err := dataset.Refresh(ctx, httpClient, sets, dataset.RefreshOptions{
    Dir: dir, Force: force,
})
```

## Adding refresh support to a source (extension point)

A source becomes refreshable by declaring a `dataset.Transform` on its
`dataset.Set`. Without one the Set is **read-only**: it still benefits from
the datadir override and is shown as `refreshable: no` by `--list`.

```go
var set = dataset.Set{
    Source:    Name,
    Version:   Version,
    Embed:     embedFS,                                   // data/<Processed.Name>
    Processed: dataset.File{Name: "foo_communes.json.gz"},
    Raw: []dataset.File{{
        Name: "foo.raw.csv",
        URL:  "https://www.data.gouv.fr/.../foo.csv",
        // SHA256: "…",                                   // optional: pin the raw
    }},
    Transform: func(ctx context.Context, raw dataset.RawSet, dst io.Writer) error {
        r, err := raw.Open("foo.raw.csv")                 // by File.Name
        if err != nil {
            return err
        }
        defer r.Close()
        // parse r, build the indexed shape, stream it to dst (gzip + json…).
        return nil
    },
}
```

`Refresh` downloads each `Raw` (reusing the project HTTP client: retries,
rate-limiting, atomic streaming, sha256), runs `Transform` into a temp file,
**validates** it (the Set's `Validate`, else a generic well-formedness check),
then atomically installs it and writes the manifest last as the commit point.

Each transform should be covered by an offline golden test: a fixture raw →
`Transform` → assert the output parses equal to the committed artifact.

A source exposes its Sets to the tooling via `gazetteer.DatasetProvider`:

```go
func (s *Source) Datasets() []dataset.Set { return []dataset.Set{set} }
```

External (out-of-tree) plugins participate identically: build a `dataset.Set`,
resolve the dir with `dataset.ResolveDir`, and pass the sets to
`dataset.Refresh`. (`--go-embed-update` is in-repo only and does not apply to
out-of-tree plugins.)

## Status

The framework (datadir override, refresh engine, CLI, manifests) is complete,
every block source is on the datadir-aware read path, and **every in-tree
block source is refreshable** - each declares its real upstream `Raw` URL(s)
and a `Transform`, with an offline golden test. The transforms were validated
end-to-end against the live upstream: each reproduces (or knowingly
supersedes, when the upstream has a newer vintage) its committed artifact.

`gazetteer refresh --list` shows `refreshable: yes` for every block-dataset
artifact (~33 artifacts across ~24 block sources, and growing). The upstream
resource URLs live in each source's `transform.go`. Prefer one that survives
the next upload, since a dated file URL dies when it is superseded:

- a data.gouv.fr resource by its stable id,
  `https://www.data.gouv.fr/fr/datasets/r/<resource-id>` (it redirects to the
  current upload; the dated `static.data.gouv.fr/resources/...` path 404s
  once replaced). The dataset API,
  `https://www.data.gouv.fr/api/1/datasets/<slug>/`, lists the resource ids;
- an endpoint that serves the latest edition, with the edition read from the
  data rather than pinned (`sitadel` downloads the DIDO datafile without a
  millésime, plus its metadata to learn which one it got);
- a transform tolerant to the edition marks the upstream moves every year
  (`lovac` reads the newest year-suffixed columns, `bpe` the newest
  `DS_BPE_<YYYY>_data.csv` member).

Where only a dated URL exists (INSEE names some files after their last
quarter or year: `chomage`), bump it and re-commit the embedded data via
`--go-embed-update` when a new edition ships. `refresh` accepts its flags
before or after the source names.

An xlsx upstream (`chomage`, both of its INSEE inputs) is read by
`helpers/xlsx`, a standard-library reader of the cell grid: a transform
never pulls a spreadsheet engine into the module graph. Every transform
uses only the standard library plus the project helpers.
