package serverless

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// repeatedCursorServer answers every request with body, whose nextCursor
// never changes, so the second page repeats the first page's cursor.
func repeatedCursorServer(t *testing.T, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return newClient("test-key", srv.URL, slog.Default(), srv.Client())
}

func TestAllVolumesReturnsNothingWhenPagingFails(t *testing.T) {
	c := repeatedCursorServer(t, `{"data":[{"id":"6a1f0d6e-5c1b-4f69-9a39-0f4c1c8b2d11","name":"model-weights","environment":"production","status":"live","logicalBytes":0,"fileCount":0,"createdAt":"2026-11-02T10:00:00Z","updatedAt":"2026-11-02T10:00:00Z"}],"nextCursor":"c1"}`)

	volumes, err := c.AllVolumes(context.Background())

	if !errors.Is(err, errRepeatedVolumeCursor) {
		t.Fatalf("err = %v, want errRepeatedVolumeCursor", err)
	}
	if volumes != nil {
		t.Fatalf("volumes = %v, want none: the pages read before the error are incomplete", volumes)
	}
}

func TestAllVolumeReferencesReturnsNothingWhenPagingFails(t *testing.T) {
	c := repeatedCursorServer(t, `{"blocking":[{"appId":"img-gen","appVersionNumber":7,"kind":"current-app-version"}],"rollbackTargets":[],"nextCursor":"r1"}`)

	refs, err := c.AllVolumeReferences(context.Background(), "model-weights")

	if !errors.Is(err, errRepeatedVolumeCursor) {
		t.Fatalf("err = %v, want errRepeatedVolumeCursor", err)
	}
	if refs != nil {
		t.Fatalf("refs = %+v, want none: the pages read before the error are incomplete", refs)
	}
}

// removalTransport answers removal requests from statuses in order, with
// Content-Type text/plain so a 200 decodes to no result, and calls after once
// it has answered the last status.
type removalTransport struct {
	statuses []int
	sent     int
	after    func()
}

func (rt *removalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	status := rt.statuses[rt.sent]
	rt.sent++
	if rt.sent == len(rt.statuses) && rt.after != nil {
		rt.after()
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"text/plain"}},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    r,
	}, nil
}

func TestRemoveVolumeFilesMarksAnErrorAfterARetryAsUncertain(t *testing.T) {
	cases := map[string]struct {
		statuses []int
		cancel   bool
	}{
		"200 without a result after a retry":  {statuses: []int{http.StatusBadGateway, http.StatusOK}},
		"cancelled while waiting to retry":    {statuses: []int{http.StatusBadGateway, http.StatusBadGateway}, cancel: true},
		"gateway statuses until out of tries": {statuses: []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rt := &removalTransport{statuses: tc.statuses}
			if tc.cancel {
				rt.after = cancel
			}
			c := newClient("test-key", "https://api.test", slog.Default(), &http.Client{Transport: rt})

			_, err := c.RemoveVolumeFiles(ctx, "model-weights", VolumeFileRemoval{})

			retried, ok := errors.AsType[*RemovalRetriedError](err)
			if !ok {
				t.Fatalf("err = %v, want a *RemovalRetriedError", err)
			}
			if retried.Attempts != len(tc.statuses) {
				t.Errorf("attempts = %d, want %d", retried.Attempts, len(tc.statuses))
			}
		})
	}
}

// TestRemoveVolumeFilesAllowsAsLongAsACompletion: a removal slower than the
// client's own timeout is waited for, not sent again.
func TestRemoveVolumeFilesAllowsAsLongAsACompletion(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"removalId":"3f1c9a52-7d0e-4b8a-9c64-1e2f5a7b8c90","volumeId":"6a1f0d6e-5c1b-4f69-9a39-0f4c1c8b2d11","changed":false,"missingPaths":[]}`))
	}))
	t.Cleanup(srv.Close)
	c := newClient("test-key", srv.URL, slog.Default(), &http.Client{Timeout: 50 * time.Millisecond})

	if _, err := c.RemoveVolumeFiles(context.Background(), "model-weights", VolumeFileRemoval{}); err != nil {
		t.Fatal(err)
	}
	if n := requests.Load(); n != 1 {
		t.Errorf("requests = %d, want 1: the removal outlasted the client timeout and was sent again", n)
	}
}
