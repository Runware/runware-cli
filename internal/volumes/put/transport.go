package put

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/runware/runware-cli/internal/buildinfo"
)

const (
	maxAnswerBytes = 64 << 10
	maxAckBytes    = 1024
	partStall      = 2 * time.Minute
)

// errPartStalled is a part exchange that made no progress for too long.
var errPartStalled = errors.New("the part upload made no progress")

// HTTPTransport sends parts over HTTPS with the part token as a bearer token and never follows a redirect.
type HTTPTransport struct {
	client      *http.Client
	stall       time.Duration
	logger      *slog.Logger
	allowTarget func(targetURL string) bool
	dedicated   bool
}

// WithTargetCheck sends a part only to an upload address allow accepts; any other is a
// protocol error and nothing is sent. Without a check every https address is used.
func (t *HTTPTransport) WithTargetCheck(allow func(targetURL string) bool) *HTTPTransport {
	t.allowTarget = allow
	return t
}

// WithLogger logs each part's number, HTTP status and byte count at debug
// level; never the upload address, the part token or the acknowledgement.
func (t *HTTPTransport) WithLogger(logger *slog.Logger) *HTTPTransport {
	t.logger = logger
	return t
}

func (t *HTTPTransport) logPart(ctx context.Context, target Target, status int, length int64) {
	if t.logger == nil || !t.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	t.logger.Debug("volume part upload", //nolint:errcheck,gosec
		"partNumber", target.PartNumber,
		"status", status,
		"bytes", length,
	)
}

// NewHTTPTransport copies client without a total timeout; nil uses a dedicated HTTP/1.1 client.
func NewHTTPTransport(client *http.Client) *HTTPTransport {
	dedicated := client == nil
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				Proxy:       traceUploadProxy(http.ProxyFromEnvironment),
				DialContext: dialUpload,
				// HTTP/2 would carry the parallel parts on one connection.
				ForceAttemptHTTP2:   false,
				MaxIdleConnsPerHost: MaxParallelism,
				TLSHandshakeTimeout: 15 * time.Second,
				// The endpoint answers once storage holds the part; a stalled answer is retried.
				ResponseHeaderTimeout: 2 * time.Minute,
				IdleConnTimeout:       90 * time.Second,
			},
		}
	}
	c := *client
	c.Timeout = 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPTransport{
		client:    &c,
		stall:     partStall,
		dedicated: dedicated,
	}
}

type ackBody struct {
	PartNumber int    `json:"partNumber"`
	Ack        string `json:"ack"`
}

type tracedPartKey struct{}

func traceUploadProxy(selectProxy func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		proxy, err := selectProxy(req)
		if proxy != nil {
			if a, ok := req.Context().Value(tracedPartKey{}).(*partTraffic); ok {
				a.recordLocal(netip.Addr{})
			}
		}
		return proxy, err
	}
}

// PutPart sends the part with the token in the Authorization header; a refusal is a *ProblemError.
func (t *HTTPTransport) PutPart(ctx context.Context, target Target, body io.Reader, length int64) (Secret, error) {
	u, err := url.Parse(target.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("%w: part %d has no https upload address", ErrProtocol, target.PartNumber)
	}
	if t.allowTarget != nil && !t.allowTarget(target.URL) {
		return "", fmt.Errorf("%w: part %d upload address is not on the platform's domain", ErrProtocol, target.PartNumber)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if b, ok := body.(*trackedBody); ok && t.dedicated && b.traffic.progress != nil {
		ctx = context.WithValue(ctx, tracedPartKey{}, b.traffic)
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn:              b.traffic.gotConn,
			GotFirstResponseByte: b.traffic.sampleBeforeClose,
		})
	}
	guard := &partBody{
		r:     body,
		stall: t.stall,
		timer: time.AfterFunc(t.stall, func() { cancel(errPartStalled) }),
	}
	defer guard.stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), guard)
	if err != nil {
		return "", fmt.Errorf("%w: part %d request is malformed", ErrProtocol, target.PartNumber)
	}
	req.ContentLength = length
	req.Header.Set("Authorization", "Bearer "+string(target.Token))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := t.client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return "", fmt.Errorf("send part %d: %w", target.PartNumber, err)
	}
	defer func() { _ = resp.Body.Close() }()
	t.logPart(ctx, target, resp.StatusCode, length)
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return "", fmt.Errorf("read the answer for part %d: %w", target.PartNumber, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", parseProblem(resp.StatusCode, answer)
	}
	var a ackBody
	if json.Unmarshal(answer, &a) != nil || a.PartNumber != target.PartNumber || a.Ack == "" || len(a.Ack) > maxAckBytes {
		return "", fmt.Errorf("%w: part %d was not acknowledged as sent", ErrProtocol, target.PartNumber)
	}
	return Secret(a.Ack), nil
}

// partBody forwards reads of a part's body until stopped and restarts the stall timer on each.
type partBody struct {
	mu      sync.Mutex
	r       io.Reader
	timer   *time.Timer
	stall   time.Duration
	stopped bool
}

func (b *partBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return 0, io.EOF
	}
	b.timer.Reset(b.stall)
	return b.r.Read(p)
}

// stop waits for a read in progress, then ends the reads and the timer.
func (b *partBody) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	b.timer.Stop()
}
