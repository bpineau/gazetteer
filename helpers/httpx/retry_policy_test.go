package httpx

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRetry_NonIdempotentIsSentOnce pins that a POST answered 500 is not
// replayed (the server may have applied it), unless the caller opts in or
// the request carries an Idempotency-Key; a GET keeps its retries.
func TestRetry_NonIdempotentIsSentOnce(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, Options{RateLimitPerHost: 1000, MaxRetries: 1, BaseRetryInterval: 1, BackoffCap: 1})

	send := func(ctx context.Context, method string, hdr http.Header) int32 {
		t.Helper()
		atomic.StoreInt32(&hits, 0)
		req, err := http.NewRequestWithContext(ctx, method, srv.URL, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		if resp, err := c.HTTPClient().Do(req); err == nil {
			_ = resp.Body.Close()
		}
		return atomic.LoadInt32(&hits)
	}
	ctx := context.Background()
	if n := send(ctx, http.MethodPost, nil); n != 1 {
		t.Errorf("POST: %d upstream executions, want 1", n)
	}
	if n := send(WithRetryUnsafe(ctx), http.MethodPost, nil); n != 2 {
		t.Errorf("POST with WithRetryUnsafe: %d executions, want 2", n)
	}
	if n := send(ctx, http.MethodPost, http.Header{"Idempotency-Key": {"k1"}}); n != 2 {
		t.Errorf("POST with Idempotency-Key: %d executions, want 2", n)
	}
	if n := send(ctx, http.MethodGet, nil); n != 2 {
		t.Errorf("GET: %d executions, want 2 (retries kept for reads)", n)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type trackingReader struct {
	r    io.Reader
	read int64
}

func (tr *trackingReader) Read(p []byte) (int, error) {
	n, err := tr.r.Read(p)
	tr.read += int64(n)
	return n, err
}

func (tr *trackingReader) Close() error { return nil }

func TestRetry_NonReplayableDoesNotBufferBody(t *testing.T) {
	t.Parallel()
	var readBeforeNext bool
	body := &trackingReader{r: strings.NewReader("streaming-payload")}
	rt := newRetryTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		readBeforeNext = body.read > 0
		_, _ = io.ReadAll(req.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), (Options{MaxRetries: 2, BaseRetryInterval: time.Millisecond, BackoffCap: time.Millisecond}).resolve())

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://example.test/upload", body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	if readBeforeNext {
		t.Fatal("non-replayable POST body was buffered before reaching inner RoundTripper")
	}
}

func TestRetry_ExpiredContextNotRetried(t *testing.T) {
	t.Parallel()
	var attempts int32
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	rt := newRetryTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		return nil, req.Context().Err()
	}), (Options{MaxRetries: 3, BaseRetryInterval: time.Millisecond, BackoffCap: time.Millisecond}).resolve())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/slow", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(req); err == nil {
		t.Fatal("expected error on expired context")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("attempts = %d, want 1 (must not retry when caller ctx is already done)", got)
	}
}

func TestRetry_BoundedDrainOnRetryableStatus(t *testing.T) {
	t.Parallel()
	var attempts int32
	bigBody := &trackingReader{r: bytes.NewReader(make([]byte, 256<<10))}
	rt := newRetryTransport(roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: bigBody}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), (Options{MaxRetries: 1, BaseRetryInterval: time.Millisecond, BackoffCap: time.Millisecond}).resolve())

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.test/big503", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	if bigBody.read > 64<<10 {
		t.Errorf("drained %d bytes from 503 body, want <= %d", bigBody.read, 64<<10)
	}
}

func TestWriteFileAtomic_RemovesTmpOnRenameFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Create a non-empty directory at target path so os.Rename fails.
	target := filepath.Join(dir, "occupied")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("hello"), 0o600); err == nil {
		t.Fatal("expected rename onto non-empty directory to fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file %q after failed rename", e.Name())
		}
	}
}
