package gazetteer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewBuilder_Defaults(t *testing.T) {
	b := NewBuilder()
	if b == nil {
		t.Fatal("NewBuilder returned nil")
	}
	if b.httpClient == nil {
		t.Errorf("default httpClient is nil")
	}
	if b.logger == nil {
		t.Errorf("default logger is nil")
	}
}

func TestBuilder_With(t *testing.T) {
	b := NewBuilder()
	s := &fakeSource{name: "a", ver: 1}
	if b.With(s) != b {
		t.Errorf("With did not return the same builder for chaining")
	}
	if len(b.sources) != 1 || b.sources[0] != s {
		t.Errorf("sources = %v, want [a]", b.sources)
	}
}

func TestBuilder_Build_ReturnsClient(t *testing.T) {
	b := NewBuilder().With(&fakeSource{name: "a", ver: 1})
	c, err := b.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if c == nil {
		t.Fatal("Build returned nil client")
	}
}

func TestBuilder_Build_DuplicateNamesError(t *testing.T) {
	b := NewBuilder().
		With(&fakeSource{name: "a", ver: 1}).
		With(&fakeSource{name: "a", ver: 2})
	if _, err := b.Build(); err == nil {
		t.Errorf("Build should error on duplicate source names")
	}
}

func TestBuilder_OptionSetters(t *testing.T) {
	customHC := &http.Client{}
	customLog := slog.Default().With("x", "y")

	b := NewBuilder().
		WithHTTPClient(customHC).
		WithLogger(customLog).
		WithMaxConcurrency(3).
		WithPerSourceTimeout(7 * time.Second).
		WithNormalizer(&fakeNormalizer{})

	if b.httpClient != customHC {
		t.Errorf("WithHTTPClient did not apply")
	}
	if b.logger != customLog {
		t.Errorf("WithLogger did not apply")
	}
	if b.maxConcur != 3 {
		t.Errorf("WithMaxConcurrency = %d, want 3", b.maxConcur)
	}
	if b.perSrcTimeout != 7*time.Second {
		t.Errorf("WithPerSourceTimeout = %v, want 7s", b.perSrcTimeout)
	}
	if b.normalizer == nil {
		t.Errorf("WithNormalizer did not apply")
	}
}

func TestClient_CollectStub(t *testing.T) {
	// Confirms Collect exists and returns a Dossier with at least the
	// listing echoed. Full behaviour tested in Task 14.
	c, _ := NewBuilder().Build()
	d := c.Collect(context.Background(), Listing{Address: "x"})
	if d.Listing.Address != "x" {
		t.Errorf("Dossier.Listing.Address = %q, want %q", d.Listing.Address, "x")
	}
	if d.Results == nil {
		t.Errorf("Dossier.Results should never be nil")
	}
}

type fakeEmptyPayload struct{ Empty bool }

func (f *fakeEmptyPayload) IsEmpty() bool { return f.Empty }

func TestCollect_RunsAllSourcesInParallel(t *testing.T) {
	var concurrency atomic.Int32
	var peakConcurrency atomic.Int32
	mkSource := func(name string) *fakeSource {
		return &fakeSource{
			name: name,
			ver:  1,
			out:  &fakeEmptyPayload{},
		}
	}
	wrap := func(s *fakeSource) Source {
		return &concurrencyTrackingSource{
			Source: s, in: &concurrency, peak: &peakConcurrency,
		}
	}

	c, _ := NewBuilder().
		With(wrap(mkSource("a"))).
		With(wrap(mkSource("b"))).
		With(wrap(mkSource("c"))).
		Build()
	d := c.Collect(context.Background(), Listing{})
	if len(d.Results) != 3 {
		t.Fatalf("Results count = %d, want 3", len(d.Results))
	}
	if peakConcurrency.Load() < 2 {
		t.Errorf("peak concurrency = %d, expected ≥ 2 (sources should run in parallel)", peakConcurrency.Load())
	}
}

type concurrencyTrackingSource struct {
	Source
	in   *atomic.Int32
	peak *atomic.Int32
}

func (c *concurrencyTrackingSource) Query(ctx context.Context, l Listing) (any, error) {
	n := c.in.Add(1)
	defer c.in.Add(-1)
	for {
		old := c.peak.Load()
		if n <= old || c.peak.CompareAndSwap(old, n) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	return c.Source.Query(ctx, l)
}

func TestCollect_StatusMapping(t *testing.T) {
	cases := []struct {
		name   string
		out    any
		err    error
		status Status
	}{
		{"ok", &fakeEmptyPayload{Empty: false}, nil, StatusOK},
		{"empty", &fakeEmptyPayload{Empty: true}, nil, StatusOKEmpty},
		{"skipped_inputs", nil, ErrInsufficientInputs, StatusSkippedPrereq},
		{"skipped_proptype", nil, ErrUnsupportedPropertyType, StatusSkippedPrereq},
		{"antibot", nil, ErrAntiBot, StatusFailedAntiBot},
		{"outdated", nil, ErrUpstreamSchemaChanged, StatusFailedOutdated},
		{"permanent", nil, ErrUpstreamPermanent, StatusFailedPermanent},
		{"transient", nil, errors.New("network blip"), StatusFailedTransient},
		{"transient_wrapped", nil, fmt.Errorf("wrap: %w", ErrUpstreamUnavailable), StatusFailedTransient},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := &fakeSource{name: c.name, ver: 1, out: c.out, err: c.err}
			cl, _ := NewBuilder().With(src).Build()
			d := cl.Collect(context.Background(), Listing{})
			got := d.Results[c.name].Status
			if got != c.status {
				t.Errorf("Status = %v, want %v", got, c.status)
			}
		})
	}
}

func TestCollect_RespectsContextCancellation(t *testing.T) {
	slow := &slowSource{delay: time.Second}
	c, _ := NewBuilder().With(slow).Build()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled
	d := c.Collect(ctx, Listing{})
	if d.Results["slow"].Status == StatusOK {
		t.Errorf("Status = OK after immediate cancel; want failure")
	}
}

func TestCollect_RecoversSourcePanic(t *testing.T) {
	// A panicking Source (typically an out-of-tree plugin bug) must not
	// take down the host process: Collect converts the panic into a
	// StatusFailedPermanent Result and the other Sources still complete.
	c, _ := NewBuilder().
		With(&panicSource{}).
		With(namedSource("steady")).
		Build()
	d := c.Collect(context.Background(), Listing{})

	r, ok := d.Results["panicky"]
	if !ok {
		t.Fatal("panicking Source produced no Result")
	}
	if r.Status != StatusFailedPermanent {
		t.Errorf("Status = %v, want %v", r.Status, StatusFailedPermanent)
	}
	if r.Err == nil || !strings.Contains(r.Err.Error(), "boom") {
		t.Errorf("Err = %v, want the panic value surfaced", r.Err)
	}
	if d.Results["steady"].Status != StatusOK {
		t.Errorf("sibling Source Status = %v, want %v", d.Results["steady"].Status, StatusOK)
	}
}

type panicSource struct{}

func (p *panicSource) Name() string                                { return "panicky" }
func (p *panicSource) Version() int                                { return 1 }
func (p *panicSource) Query(context.Context, Listing) (any, error) { panic("boom") }

type slowSource struct{ delay time.Duration }

func (s *slowSource) Name() string { return "slow" }
func (s *slowSource) Version() int { return 1 }
func (s *slowSource) Query(ctx context.Context, _ Listing) (any, error) {
	select {
	case <-time.After(s.delay):
		return &fakeEmptyPayload{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// namedSource is a no-op Source identified only by its Name, for roster tests.
type namedSource string

func (n namedSource) Name() string                                { return string(n) }
func (n namedSource) Version() int                                { return 1 }
func (n namedSource) Query(context.Context, Listing) (any, error) { return &fakeEmptyPayload{}, nil }

func TestBuilderWithout(t *testing.T) {
	c, err := NewBuilder().
		With(namedSource("a")).
		With(namedSource("b")).
		With(namedSource("c")).
		Without("b", "absent"). // "absent" is a no-op; "b" is dropped
		Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	got := make(map[string]bool, len(c.sources))
	for _, s := range c.sources {
		got[s.Name()] = true
	}
	if !got["a"] || !got["c"] {
		t.Fatalf("Without dropped a kept source: have %v, want a and c", got)
	}
	if got["b"] {
		t.Fatalf("Without did not drop %q: have %v", "b", got)
	}
	if len(c.sources) != 2 {
		t.Fatalf("roster size = %d, want 2 (a, c)", len(c.sources))
	}

	// No-op: Without() with no names returns the roster unchanged.
	c2, _ := NewBuilder().With(namedSource("x")).Without().Build()
	if len(c2.sources) != 1 {
		t.Fatalf("Without() with no names changed the roster: size %d, want 1", len(c2.sources))
	}
}

func TestCollectSome(t *testing.T) {
	c, err := NewBuilder().
		With(namedSource("a")).
		With(namedSource("b")).
		With(namedSource("c")).
		Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	d := c.CollectSome(context.Background(), Listing{}, "a", "c", "absent")
	if _, ok := d.Results["a"]; !ok {
		t.Errorf("CollectSome dropped requested source %q", "a")
	}
	if _, ok := d.Results["c"]; !ok {
		t.Errorf("CollectSome dropped requested source %q", "c")
	}
	if _, ok := d.Results["b"]; ok {
		t.Errorf("CollectSome ran unrequested source %q", "b")
	}
	if len(d.Results) != 2 {
		t.Errorf("CollectSome ran %d sources, want 2 (a, c)", len(d.Results))
	}
	// No names ⇒ empty partial Dossier (runs nothing).
	if e := c.CollectSome(context.Background(), Listing{}); len(e.Results) != 0 {
		t.Errorf("CollectSome() with no names ran %d sources, want 0", len(e.Results))
	}
}

// TestPerSourceTimeout_CutsSlowSourceKeepsFast verifies that a Source
// overrunning the per-source deadline is cut and classified transient,
// while a fast sibling still returns data, and that ElapsedMS is populated
// for the run that was cut (proving it stopped well before its own delay).
func TestPerSourceTimeout_CutsSlowSourceKeepsFast(t *testing.T) {
	slow := &slowSource{delay: 5 * time.Second} // would far outlast the deadline
	c, _ := NewBuilder().
		With(slow).
		With(namedSource("fast")).
		WithPerSourceTimeout(20 * time.Millisecond).
		Build()

	d := c.Collect(context.Background(), Listing{})

	got := d.Results["slow"]
	if got.Status != StatusFailedTransient {
		t.Errorf("slow Status = %v, want %v (deadline ⇒ transient)", got.Status, StatusFailedTransient)
	}
	if got.ElapsedMS <= 0 {
		t.Errorf("slow ElapsedMS = %d, want > 0 (timing must be populated)", got.ElapsedMS)
	}
	if got.ElapsedMS > 2000 {
		t.Errorf("slow ElapsedMS = %d, want well under the 5s delay (it was cut)", got.ElapsedMS)
	}

	if fast := d.Results["fast"]; fast.Status != StatusOK {
		t.Errorf("fast Status = %v, want %v (siblings unaffected)", fast.Status, StatusOK)
	}
}

// TestPerSourceTimeout_ZeroDisablesCut verifies that with no timeout a slow
// Source runs to completion (no cut) and still reports its ElapsedMS.
func TestPerSourceTimeout_ZeroDisablesCut(t *testing.T) {
	slow := &slowSource{delay: 30 * time.Millisecond}
	c, _ := NewBuilder().With(slow).Build() // perSrcTimeout == 0 (disabled)

	d := c.Collect(context.Background(), Listing{})

	got := d.Results["slow"]
	if got.Status != StatusOK {
		// slowSource returns a non-empty &fakeEmptyPayload{} on completion.
		t.Errorf("slow Status = %v, want %v (no cut when timeout disabled)", got.Status, StatusOK)
	}
	if got.ElapsedMS <= 0 {
		t.Errorf("slow ElapsedMS = %d, want > 0", got.ElapsedMS)
	}
}

// gateSource records every Query and then blocks until the Collect ctx is
// done. Several instances share the counter and the `started` channel, so a
// test can wait for the first one to enter Query.
type gateSource struct {
	name    string
	calls   *atomic.Int32
	started chan struct{}
}

func (g *gateSource) Name() string { return g.name }
func (g *gateSource) Version() int { return 1 }
func (g *gateSource) Query(ctx context.Context, _ Listing) (any, error) {
	g.calls.Add(1)
	select {
	case g.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// The concurrency cap governs EXECUTION, not just goroutines: once the
// Collect is abandoned, the Sources still queued behind the semaphore must
// not be run at all. Before the ctx arm on the acquisition, a cancelled
// Collect kept draining its backlog and issued every remaining Query.
func TestCollect_CancelledCollectDoesNotRunQueuedSources(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	b := NewBuilder().WithMaxConcurrency(1)
	names := []string{"one", "two", "three", "four"}
	for _, n := range names {
		b = b.With(&gateSource{name: n, calls: &calls, started: started})
	}
	c, err := b.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Dossier, 1)
	go func() { done <- c.Collect(ctx, Listing{}) }()

	<-started // one Source holds the single slot
	cancel()
	d := <-done

	if got := calls.Load(); got != 1 {
		t.Errorf("Query calls = %d, want 1 (the queued Sources must not run)", got)
	}
	if len(d.Results) != len(names) {
		t.Fatalf("Results count = %d, want %d (every Source must carry a Result)", len(d.Results), len(names))
	}
	notRun := 0
	for _, n := range names {
		r, ok := d.Results[n]
		if !ok {
			t.Fatalf("Results[%q] missing", n)
		}
		if r.Status != StatusFailedTransient {
			t.Errorf("Results[%q].Status = %v, want %v", n, r.Status, StatusFailedTransient)
		}
		if r.Err == nil || !errors.Is(r.Err, context.Canceled) {
			t.Errorf("Results[%q].Err = %v, want a context.Canceled chain", n, r.Err)
		}
		if strings.Contains(fmt.Sprint(r.Err), "not run") {
			notRun++
			if r.ElapsedMS != 0 {
				t.Errorf("Results[%q].ElapsedMS = %d, want 0 (never ran)", n, r.ElapsedMS)
			}
			if r.Version != 1 {
				t.Errorf("Results[%q].Version = %d, want the Source's version", n, r.Version)
			}
		}
	}
	if notRun != len(names)-1 {
		t.Errorf("%d Results marked not run, want %d", notRun, len(names)-1)
	}
	cancel()
}

// lateFallbackSource waits for its context to end, then answers a
// nonempty value with a nil error: the shape of a Source that swallows its
// cut fetches into a fallback reading.
type lateFallbackSource struct{}

func (lateFallbackSource) Name() string { return "late" }
func (lateFallbackSource) Version() int { return 1 }
func (lateFallbackSource) Query(ctx context.Context, _ Listing) (any, error) {
	<-ctx.Done()
	return &struct{ V int }{V: 42}, nil
}

// TestPerSourceTimeout_LateNilErrorIsAFailure pins that a Source returning
// after its deadline is not recorded as a success because it said nil.
func TestPerSourceTimeout_LateNilErrorIsAFailure(t *testing.T) {
	c, _ := NewBuilder().With(lateFallbackSource{}).WithPerSourceTimeout(time.Millisecond).Build()
	got := c.Collect(context.Background(), Listing{}).Results["late"]
	if got.Status != StatusFailedTransient || got.Err == nil || got.Data != nil {
		t.Errorf("late source: status %v err %v data %v, want transient failure without data", got.Status, got.Err, got.Data)
	}
	if !errors.Is(got.Err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to wrap context.DeadlineExceeded", got.Err)
	}
}

func TestBuilder_WithLoggerNilDoesNotPanic(t *testing.T) {
	c, err := NewBuilder().
		WithLogger(nil).
		Without("unknown_source").
		Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	_ = c.CollectSome(context.Background(), Listing{}, "also_unknown")
}
