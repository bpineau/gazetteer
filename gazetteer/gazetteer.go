package gazetteer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"sort"
	"sync"
	"time"
)

// Builder configures a Client. Use NewBuilder, chain With* methods, call
// Build. After Build the Builder may be discarded.
type Builder struct {
	sources       []Source
	httpClient    *http.Client
	logger        *slog.Logger
	maxConcur     int
	perSrcTimeout time.Duration
	normalizer    Normalizer
}

// NewBuilder returns a Builder pre-populated with sane defaults
// (DefaultHTTPClient, i.e. a plain client with a DefaultHTTPTimeout deadline,
// and slog.Default(); Cache falls back to the package-level default via
// CacheFrom). Override any default with the corresponding With* method.
func NewBuilder() *Builder {
	return &Builder{
		httpClient: DefaultHTTPClient,
		logger:     slog.Default(),
	}
}

// With adds a Source to the Builder. Returns the Builder for chaining.
func (b *Builder) With(s Source) *Builder {
	b.sources = append(b.sources, s)
	return b
}

// Without removes every already-added Source whose Name matches one of names.
// Unknown names are ignored (a warning is logged, since a name matching no
// added Source is usually a typo). Returns the Builder for chaining.
//
// It is meant to prune Sources a caller never consumes - cutting their fetch
// latency and failure surface - while keeping the rest of a pre-populated
// roster intact (e.g. factory.BuilderDefault), including Sources added to that
// roster later. Call it after the With chain so every default is present to
// filter. Since Collect runs Sources independently (none reads another's
// Result), dropping an unconsumed Source cannot affect the others.
func (b *Builder) Without(names ...string) *Builder {
	if len(names) == 0 {
		return b
	}
	drop := make(map[string]bool, len(names))
	for _, n := range names {
		drop[n] = true
	}
	present := make(map[string]bool, len(b.sources))
	kept := b.sources[:0]
	for _, s := range b.sources {
		present[s.Name()] = true
		if !drop[s.Name()] {
			kept = append(kept, s)
		}
	}
	b.sources = kept
	for _, n := range names {
		if !present[n] {
			b.logger.Warn("Without: no added Source matches name; ignoring", "name", n)
		}
	}
	return b
}

// WithHTTPClient overrides the default HTTP client propagated to Sources.
//
// The client is stored on ctx via WithHTTPClient when Client.Collect runs;
// each Source reads it via HTTPClientFrom(ctx). Sources MAY still override
// with their own Options.HTTPClient - see WithHTTPClient docstring for the
// precedence rule across the shipped Sources.
func (b *Builder) WithHTTPClient(c *http.Client) *Builder {
	b.httpClient = c
	return b
}

// WithLogger overrides the default slog.Logger propagated to Sources.
// Passing nil falls back to slog.Default().
func (b *Builder) WithLogger(l *slog.Logger) *Builder {
	if l == nil {
		l = slog.Default()
	}
	b.logger = l
	return b
}

// WithMaxConcurrency caps the number of Sources executed in parallel by
// Client.Collect. Zero or negative = unlimited.
//
// The cap governs EXECUTION: a Source still queued for a slot when the
// Collect ctx is cancelled (or its deadline passes) is not run at all. Its
// Result then carries StatusFailedTransient and an Err wrapping the
// cancellation cause, so the Dossier still holds one Result per Source.
func (b *Builder) WithMaxConcurrency(n int) *Builder {
	b.maxConcur = n
	return b
}

// WithPerSourceTimeout bounds how long any single Source may run inside a
// Collect. Each Source's Query receives a context derived from the Collect
// ctx with this deadline; a Source that overruns is cut and its Result is
// classified StatusFailedTransient (the deadline surfaces as
// context.DeadlineExceeded, which the Status taxonomy treats as
// retryable), while its fast siblings complete normally. Every Result -
// including the timed-out one - carries its ElapsedMS.
//
// Enforcement is cooperative: Query runs synchronously, so a Source that
// ignores its context is not interrupted, only judged when it returns. A
// Source that returns after its context ended is a failure whatever it
// returned: a value built once the deadline had cut its fetches (a
// fallback, a partial reading) is not trusted as a successful Result, so
// Data is dropped and the Status is StatusFailedTransient.
//
// The default is 0 (disabled): no per-source deadline, matching the
// historical behavior. This is deliberate - "the data is the product",
// and multi-request Sources (dvf's per-section fan-out, osm's mirror
// ladder) can legitimately run for minutes to return complete data, so
// the library does not silently truncate them out of the box. Only httpx
// bounds an individual request (60 s). Latency-sensitive callers that must
// bound the whole Dossier - e.g. an interactive endpoint - should opt in
// to a generous ceiling (45 s is a reasonable starting point: longer than
// any single HTTP request, short enough to cap the worst case). A Source
// that overruns loses only its own contribution; the Dossier degrades
// gracefully to a partial answer.
//
// Zero or negative disables the bound. The factory does opt in on its
// callers' behalf: a Client from factory.NewDefault carries
// factory.DefaultPerSourceTimeout (45 s), overridable via
// factory.Options.PerSourceTimeout or by chaining this method on
// factory.BuilderDefault(ctx, opts).WithPerSourceTimeout(d).Build().
func (b *Builder) WithPerSourceTimeout(d time.Duration) *Builder {
	b.perSrcTimeout = d
	return b
}

// WithNormalizer installs a Normalizer on the Builder. The built
// Client exposes a Normalize method that delegates to it. When no
// Normalizer is installed, Client.Normalize returns
// ErrNormalizerNotConfigured.
func (b *Builder) WithNormalizer(n Normalizer) *Builder {
	b.normalizer = n
	return b
}

// Build finalises the configuration and returns an immutable Client.
// Errors when two Sources share a Name (a programming error).
func (b *Builder) Build() (*Client, error) {
	names := make(map[string]bool, len(b.sources))
	for _, s := range b.sources {
		if names[s.Name()] {
			return nil, fmt.Errorf("gazetteer: duplicate Source name %q", s.Name())
		}
		names[s.Name()] = true
	}
	c := &Client{
		sources:       append([]Source(nil), b.sources...),
		httpClient:    b.httpClient,
		logger:        b.logger,
		maxConcur:     b.maxConcur,
		perSrcTimeout: b.perSrcTimeout,
		normalizer:    b.normalizer,
	}
	return c, nil
}

// Client is the immutable, ready-to-use compiler of Dossiers.
type Client struct {
	sources       []Source
	httpClient    *http.Client
	logger        *slog.Logger
	maxConcur     int
	perSrcTimeout time.Duration
	normalizer    Normalizer
}

// Collect runs every configured Source in parallel, populates a Dossier
// with one Result per Source, and returns. Errors from individual
// Sources are translated to Result.Status via classifyErr; Collect
// itself does not return an error. A Source that panics (typically an
// out-of-tree plugin bug) is recovered: its Result carries
// StatusFailedPermanent and the panic message, and the other Sources
// complete normally.
//
// Concurrency is unlimited unless WithMaxConcurrency was set. The shared
// ctx propagates HTTP client / logger to each Source via the context-key
// helpers. Sources that need a persistent kvcache.Cache
// receive it via their own Options field instead of a framework slot.
func (c *Client) Collect(ctx context.Context, l Listing) Dossier {
	return c.collect(ctx, l, c.sources)
}

// SourceNames returns the names of every Source configured on this
// Client, sorted. Use it to validate CollectSome subsets up front, to
// compute "everything except X" allow-lists, or to render what a Collect
// will run. (Contrast with gazetteer.RegisteredNames, which lists every
// Result type registered process-wide - including Sources this Client
// was built without.)
func (c *Client) SourceNames() []string {
	names := make([]string, 0, len(c.sources))
	for _, s := range c.sources {
		names = append(names, s.Name())
	}
	sort.Strings(names)
	return names
}

// CollectSome runs only the configured Sources whose Name is in names, in
// parallel, and returns a partial Dossier - Sources not named are skipped.
// A name matching no configured Source is ignored but logged as a warning
// (it is usually a typo and yields no Result for that name). Semantics
// otherwise match Collect. Use it to fetch a fast, decision-critical subset
// (e.g. cheap embedded Sources) before paying for the full roster's slow live
// APIs.
func (c *Client) CollectSome(ctx context.Context, l Listing, names ...string) Dossier {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	sel := make([]Source, 0, len(want))
	matched := make(map[string]bool, len(want))
	for _, s := range c.sources {
		if want[s.Name()] {
			sel = append(sel, s)
			matched[s.Name()] = true
		}
	}
	for n := range want {
		if !matched[n] {
			c.logger.Warn("CollectSome: no configured Source matches name; it will produce no Result", "name", n)
		}
	}
	return c.collect(ctx, l, sel)
}

// collect is the shared parallel runner behind Collect and CollectSome.
func (c *Client) collect(ctx context.Context, l Listing, sources []Source) Dossier {
	started := time.Now()

	ctx = WithHTTPClient(ctx, c.httpClient)
	ctx = WithLogger(ctx, c.logger)

	var sem chan struct{}
	if c.maxConcur > 0 {
		sem = make(chan struct{}, c.maxConcur)
	}

	results := make(map[string]Result, len(sources))
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, s := range sources {
		wg.Go(func() {
			if sem != nil {
				if err := acquire(ctx, sem); err != nil {
					// The Collect was abandoned (caller cancel, ctx deadline)
					// while this Source queued for a slot: the cap governs
					// EXECUTION, so a cancelled Collect must not go on running
					// the whole backlog. Record the cancellation as the
					// retryable failure it is, keeping one Result per Source.
					mu.Lock()
					results[s.Name()] = notRunResult(s, err)
					mu.Unlock()
					return
				}
				defer func() { <-sem }()
			}
			r := runOne(ctx, s, l, c.perSrcTimeout)
			mu.Lock()
			results[s.Name()] = r
			mu.Unlock()
		})
	}
	wg.Wait()

	return Dossier{
		Listing:    l,
		Results:    results,
		StartedAt:  started,
		FinishedAt: time.Now(),
	}
}

// acquire takes one slot of the concurrency semaphore, giving up as soon as
// ctx is done. An abandoned Collect must never start another Source, so the
// ctx is checked both before and after the select: a select whose two arms are
// both ready picks pseudo-randomly, and taking a slot from a cancelled Collect
// would let the backlog trickle through one Source at a time.
func acquire(ctx context.Context, sem chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case sem <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-sem // hand the slot back
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// notRunResult is the envelope for a Source that never ran because the
// Collect was cancelled while it waited for a concurrency slot. Status comes
// from the same classifyErr taxonomy as a real failure (context.Canceled and
// context.DeadlineExceeded both land on StatusFailedTransient: a fresh run
// retries them), and ElapsedMS stays 0 since no Query was issued.
func notRunResult(s Source, err error) Result {
	return Result{
		Name:      s.Name(),
		Version:   s.Version(),
		Status:    classifyErr(err),
		FetchedAt: time.Now(),
		Err:       fmt.Errorf("source %s not run: %w", s.Name(), err),
	}
}

func runOne(ctx context.Context, s Source, l Listing, timeout time.Duration) (r Result) {
	start := time.Now()
	r = Result{
		Name:      s.Name(),
		Version:   s.Version(),
		FetchedAt: start,
	}
	// Record the elapsed time for every run - success, empty, failure,
	// timeout, or recovered panic. Registered first so it runs LAST
	// (defers are LIFO), capturing the final Result after the panic
	// recovery below has stamped its Status.
	defer func() { r.ElapsedMS = time.Since(start).Milliseconds() }()
	// A panicking Source (typically an out-of-tree plugin bug) must not
	// take down the host process mid-Collect: convert the panic into a
	// permanent failure on this Source's Result and let the siblings
	// finish. Permanent, not transient: a panic is a programming error
	// that a retry will only reproduce.
	defer func() {
		if v := recover(); v != nil {
			r.Err = fmt.Errorf("source %s panicked: %v", s.Name(), v)
			r.Status = StatusFailedPermanent
			r.Data = nil
			LoggerFrom(ctx).Error("source panicked; recovered",
				"source", s.Name(), "panic", v, "stack", string(debug.Stack()))
		}
	}()
	// Bound this single Source so a slow multi-request Source (dvf's
	// per-section fan-out, osm's mirror ladder) cannot drag the whole
	// Collect. The deadline surfaces as context.DeadlineExceeded, which
	// classifyErr routes to StatusFailedTransient (retryable). Disabled
	// when timeout <= 0.
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	data, err := s.Query(ctx, l)
	if err == nil && ctx.Err() != nil {
		// The Source answered after its deadline (or the Collect's
		// cancellation): whatever it built then was built without the
		// fetches the deadline cut, so it is not a successful reading.
		err = fmt.Errorf("source %s returned after its context ended: %w", s.Name(), context.Cause(ctx))
	}
	if err != nil {
		r.Err = err
		r.Status = classifyErr(err)
		return r
	}
	r.Data = data
	r.Status = StatusOK
	if er, ok := data.(EmptyReporter); ok && er.IsEmpty() {
		r.Status = StatusOKEmpty
	}
	if ev, ok := data.(Evidencer); ok {
		r.Evidence = ev.Evidence()
	} else {
		// The shipped convention is an `Evidence` FIELD on the typed
		// Result (tagged json:"-"), which by Go's rules cannot coexist
		// with an `Evidence()` method - so a conventional Result can
		// never satisfy Evidencer. Pick the field up reflectively so
		// the envelope slot (and the Dossier JSON "evidence" key) works
		// for every source, not just custom Evidencer implementations.
		r.Evidence = evidenceField(data)
	}
	return r
}

// evidenceField returns the value of an exported, non-zero `Evidence`
// struct field on data (a pointer to struct, per the Source contract),
// or nil. One FieldByName per Result - negligible next to a Query.
func evidenceField(data any) any {
	v := reflect.ValueOf(data)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	f := v.FieldByName("Evidence")
	if !f.IsValid() || !f.CanInterface() || f.IsZero() {
		return nil
	}
	return f.Interface()
}

// classifyErr maps a Source-returned error to the public Status taxonomy.
// Each sentinel has an explicit arm so the table self-documents:
// removing an arm makes the change visible in a diff rather than
// silently rerouting through the default StatusFailedTransient.
func classifyErr(err error) Status {
	switch {
	case errors.Is(err, ErrInsufficientInputs), errors.Is(err, ErrUnsupportedPropertyType):
		return StatusSkippedPrereq
	case errors.Is(err, ErrAntiBot):
		return StatusFailedAntiBot
	case errors.Is(err, ErrUpstreamSchemaChanged):
		return StatusFailedOutdated
	case errors.Is(err, ErrUpstreamPermanent):
		return StatusFailedPermanent
	case errors.Is(err, ErrUpstreamUnavailable),
		errors.Is(err, ErrSourceCircuitTripped):
		return StatusFailedTransient
	default:
		// Anything Sources return without wrapping a known sentinel
		// (raw context.DeadlineExceeded, ad-hoc errors, …) lands here.
		// Treat as transient so a stateful runner retries.
		return StatusFailedTransient
	}
}
