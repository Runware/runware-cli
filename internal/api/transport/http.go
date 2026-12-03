package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/runware/runware-cli/internal/agents"
	"github.com/runware/runware-cli/internal/buildinfo"
)

// Compile-time interface check.
var _ Transport = (*HTTPTransport)(nil)

const defaultHTTPTimeout = 180 * time.Second

// HTTPTransport implements [Transport] using the Runware REST API.
type HTTPTransport struct {
	apiKey     string
	baseURL    string
	userAgent  string
	logger     *slog.Logger
	httpClient *http.Client
}

// httpTransportOptions holds the configurable settings for HTTPTransport.
type httpTransportOptions struct {
	timeout    time.Duration
	httpClient *http.Client
}

// HTTPTransportOption is a functional option for DialHTTP.
type HTTPTransportOption func(*httpTransportOptions)

// WithTimeout sets the HTTP client timeout. Ignored if WithHTTPClient is also provided.
func WithTimeout(d time.Duration) HTTPTransportOption {
	return func(o *httpTransportOptions) {
		o.timeout = d
	}
}

// WithHTTPClient replaces the default HTTP client entirely. When provided,
// WithTimeout has no effect — the caller is responsible for the client's timeout.
func WithHTTPClient(c *http.Client) HTTPTransportOption {
	return func(o *httpTransportOptions) {
		o.httpClient = c
	}
}

// DialHTTP creates an HTTP transport for the given API key and base URL.
// The ctx argument is accepted for interface symmetry but is not used — HTTP
// is stateless and requires no connection handshake.
// Default timeout is 180s, longer than the server's 120s wait on a sync request.
// Use WithTimeout or WithHTTPClient to override.
func DialHTTP(_ context.Context, apiKey, baseURL string, logger *slog.Logger, opts ...HTTPTransportOption) (*HTTPTransport, error) {
	if err := checkBaseURL(baseURL, "http", "https"); err != nil {
		return nil, err
	}
	o := httpTransportOptions{
		timeout: defaultHTTPTimeout,
	}
	for _, opt := range opts {
		opt(&o)
	}
	client := o.httpClient
	if client == nil {
		client = &http.Client{Timeout: o.timeout}
	}
	ua := buildinfo.UserAgent()
	if agent := agents.Detect(); agent != "" {
		ua += " agent/" + string(agent)
	}
	return &HTTPTransport{
		apiKey:     apiKey,
		baseURL:    baseURL,
		userAgent:  ua,
		logger:     logger,
		httpClient: client,
	}, nil
}

// Close is a no-op for HTTP; the transport is stateless.
func (t *HTTPTransport) Close() error {
	return nil
}

// Send marshals tasks, POSTs to the API, and returns the response data items.
// API-level errors are converted to Go errors before returning.
func (t *HTTPTransport) Send(ctx context.Context, tasks []any) ([]json.RawMessage, error) {
	if t.apiKey == "" {
		return nil, ErrNoAPIKey
	}

	body, metas, err := marshalAndExtractTaskMeta(tasks)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	if t.logger != nil && t.logger.Enabled(ctx, slog.LevelDebug) {
		var pretty bytes.Buffer
		json.Indent(&pretty, body, "", "  ")                                 //nolint:errcheck,gosec
		t.logger.Debug("request", "url", t.baseURL, "body", pretty.String()) //nolint:errcheck,gosec
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.apiKey)
	req.Header.Set("User-Agent", t.userAgent)

	// sent says whether the latest attempt wrote the request: net/http may try
	// again on another connection, and GetConn starts each attempt.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) {
			sent.Store(false)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				sent.Store(true)
			}
		},
	}))

	start := time.Now()
	resp, err := t.httpClient.Do(req)
	elapsed := time.Since(start)

	if err != nil {
		if lost := t.replyLost(ctx, sent.Load(), 0, metas, err); lost != nil {
			return nil, lost
		}
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		if lost := t.replyLost(ctx, sent.Load(), resp.StatusCode, metas, err); lost != nil {
			return nil, lost
		}
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if t.logger != nil && t.logger.Enabled(ctx, slog.LevelDebug) {
		t.logger.Debug("response", "status", resp.StatusCode, "elapsed", elapsed.Round(time.Millisecond), "body", string(respBody)) //nolint:errcheck,gosec
	}

	var apiResp APIResponse
	if err = json.Unmarshal(respBody, &apiResp); err != nil {
		// An HTTP/1 reply framed by the connection closing ends without an error
		// when the connection drops, so its JSON is what shows it was cut. One
		// with a length or chunks fails in ReadAll instead when it is cut, and
		// so does an HTTP/2 reply, or a gzip one, which net/http decompresses
		// and reports with no length.
		closeFramed := resp.ProtoMajor == 1 && !resp.Uncompressed && resp.ContentLength < 0 && len(resp.TransferEncoding) == 0
		if cut := cutJSON(respBody); closeFramed && cut != nil {
			if lost := t.replyLost(ctx, sent.Load(), resp.StatusCode, metas, cut); lost != nil {
				return nil, lost
			}
			// A cut reply that is not lost still failed to arrive, as one that
			// fails in ReadAll does, so it stays a connection error: a read-back
			// tries its read again.
			err = cut
		}
		return nil, &UnreadableReplyError{
			StatusCode: resp.StatusCode,
			Err:        err,
		}
	}

	if len(apiResp.Errors) > 0 {
		e := apiResp.Errors[0]
		e.StatusCode = resp.StatusCode
		return nil, &e
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		if apiErr := ParseAPIError(respBody, resp.StatusCode); apiErr.Message != "" {
			return nil, apiErr
		}
		return nil, CreateRunwareError(
			"serverError",
			fmt.Sprintf("HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode)),
			RunwareErrorDetails{StatusCode: resp.StatusCode},
		)
	}

	return apiResp.Data, nil
}

// replyLost returns a ConnectionLostError for the first task when the request
// was written and its reply never came, the case where the API may have
// received and run it. A request that never left whole keeps its own error: one
// whose connection could not be opened, or whose write failed, which
// WroteRequest cannot rule out on HTTP/1.1, since it fires once the request is
// buffered and before it is flushed. So does one the caller canceled.
//
// Only a reply that can hold a billed result is lost: the reply to an
// inference task, with a 2xx status when status is not 0, which means none
// came. A cut refusal, such as a 401 or a 429, keeps its own error, and so do
// the utilities, such as an upload, which name no model.
func (t *HTTPTransport) replyLost(ctx context.Context, sent bool, status int, metas []taskMeta, cause error) *ConnectionLostError {
	if !sent || len(metas) == 0 || metas[0].Model == "" {
		return nil
	}
	if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return nil
	}
	if opErr, ok := errors.AsType[*net.OpError](cause); ok && opErr.Op == "write" {
		return nil
	}
	select {
	case <-ctx.Done():
		return nil
	default:
	}
	m := metas[0]
	if t.logger != nil {
		t.logger.Debug("reply lost after the request was sent", "taskUUID", m.UUID, "err", cause)
	}
	return &ConnectionLostError{
		TaskUUID:       m.UUID,
		TaskType:       m.TaskType,
		DeliveryMethod: m.DeliveryMethod,
		Cause:          cause,
	}
}

// cutJSON returns io.ErrUnexpectedEOF when body is JSON that stops before its
// end, or is empty, as a close-framed body is when the connection drops right
// after the headers. It returns nil for a complete document or one that is not
// JSON at all, such as a gateway's error page.
func cutJSON(body []byte) error {
	var v any
	err := json.NewDecoder(bytes.NewReader(body)).Decode(&v)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return nil
}
