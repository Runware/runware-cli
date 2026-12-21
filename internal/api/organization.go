package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/buildinfo"
)

const (
	// keyOrganizationTimeout bounds the whole call when the caller gives no client.
	keyOrganizationTimeout = 15 * time.Second
	// maxKeyOrganizationReply is far above any answer of the route.
	maxKeyOrganizationReply = 64 << 10
)

// ErrKeyOrganizationUnreadable is a successful answer of the organization
// lookup that does not hold an organization id.
var ErrKeyOrganizationUnreadable = errors.New("the organization lookup answered with no readable organization id")

// KeyOrganizationStatusError is an answer of the organization lookup that is
// neither an organization id nor a refusal of the API key.
type KeyOrganizationStatusError struct {
	StatusCode int
}

func (e *KeyOrganizationStatusError) Error() string {
	return fmt.Sprintf("the organization lookup answered HTTP %d", e.StatusCode)
}

// Retryable reports whether the same lookup may succeed later: the API was
// rate limited or failed on its side, rather than answering for good.
func (e *KeyOrganizationStatusError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
}

// keyOrganizationField is the member of GET /api-key/organization's answer
// that holds the organization id. It is matched exactly: encoding/json would
// also accept another spelling of it.
const keyOrganizationField = "organizationUUID"

// KeyOrganization returns the organization the API key belongs to, from
// GET <baseURL>/api-key/organization. It answers for any active API key of
// an organization with Serverless access, whatever the key may access. baseURL must be HTTPS, or HTTP on a loopback
// host. Redirects are not followed, so the key goes to baseURL's host only.
// client is nil for the default client. A refused key is an error
// transport.IsAuthError reports. Any other refusal, a 401 or 403 with an API
// error in its body, is that API error as a *transport.RunwareError. It logs
// nothing.
func KeyOrganization(ctx context.Context, client *http.Client, apiKey, baseURL string) (uuid.UUID, error) {
	if apiKey == "" {
		return uuid.Nil, transport.ErrNoAPIKey
	}
	target, err := keyOrganizationURL(baseURL)
	if err != nil {
		return uuid.Nil, err
	}
	noRedirects := http.Client{Timeout: keyOrganizationTimeout}
	if client != nil {
		noRedirects = *client
	}
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &noRedirects
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return uuid.Nil, fmt.Errorf("look up the API key's organization: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", buildinfo.UserAgent())

	resp, err := client.Do(req)
	if err != nil {
		return uuid.Nil, fmt.Errorf("look up the API key's organization: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeyOrganizationReply))
	if err != nil {
		return uuid.Nil, fmt.Errorf("look up the API key's organization: %w", err)
	}

	// Only a refusal (a 401 or 403 with an API error in its body) passes the
	// API's own error on: a refused key, which the CLI prints with its hint
	// about the API key, or another reason, such as the caller's IP address,
	// which setting the organization would not fix. Any other answer, a 429
	// or 5xx whatever its body says among them, becomes a fixed line, so no
	// text from the reply is printed beside the advice on how to set the
	// organization.
	if resp.StatusCode != http.StatusOK {
		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && json.Valid(body) {
			if apiErr := transport.ParseAPIError(body, resp.StatusCode); transport.IsAuthError(apiErr) || isReadableAPIError(apiErr) {
				return uuid.Nil, apiErr
			}
		}
		return uuid.Nil, &KeyOrganizationStatusError{
			StatusCode: resp.StatusCode,
		}
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(body, &reply); err != nil {
		return uuid.Nil, ErrKeyOrganizationUnreadable
	}
	raw, ok := reply[keyOrganizationField]
	if !ok {
		return uuid.Nil, errors.New("the API named no organization for the API key")
	}
	var organization uuid.UUID
	if err := json.Unmarshal(raw, &organization); err != nil {
		return uuid.Nil, ErrKeyOrganizationUnreadable
	}
	if organization == uuid.Nil {
		return uuid.Nil, errors.New("the API named no organization for the API key")
	}
	return organization, nil
}

// isReadableAPIError reports whether apiErr was decoded from an API error
// object that names a code and a message, rather than made up from a body of
// another shape.
func isReadableAPIError(apiErr *transport.RunwareError) bool {
	return len(apiErr.RawItem) > 0 && apiErr.RawCode != "" && apiErr.Message != ""
}

// keyOrganizationURL is the route under baseURL, which must be an absolute
// HTTPS URL such as the inference API's, or HTTP on a loopback host.
func keyOrganizationURL(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname()))) {
		return "", fmt.Errorf("%w %q: must be an absolute https URL, or http on a loopback host", transport.ErrInvalidBaseURL, baseURL)
	}
	return u.JoinPath("api-key", "organization").String(), nil
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
