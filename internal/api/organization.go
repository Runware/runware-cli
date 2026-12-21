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

// keyOrganizationReply is the answer of GET /api-key/organization.
type keyOrganizationReply struct {
	OrganizationUUID uuid.UUID `json:"organizationUuid"`
}

// KeyOrganization returns the organization the API key belongs to, from
// GET <baseURL>/api-key/organization. It answers for any active API key of
// an organization with Serverless access, whatever the key may access. baseURL must be HTTPS, or HTTP on a loopback
// host. Redirects are not followed, so the key goes to baseURL's host only.
// client is nil for the default client. A refused key is an error
// transport.IsAuthError reports. It logs nothing.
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

	if resp.StatusCode != http.StatusOK {
		if !json.Valid(body) {
			return uuid.Nil, &transport.UnreadableReplyError{
				StatusCode: resp.StatusCode,
				Err:        errors.New("the reply is not JSON"),
			}
		}
		return uuid.Nil, transport.ParseAPIError(body, resp.StatusCode)
	}
	var reply keyOrganizationReply
	if err := json.Unmarshal(body, &reply); err != nil {
		return uuid.Nil, &transport.UnreadableReplyError{
			StatusCode: resp.StatusCode,
			Err:        err,
		}
	}
	if reply.OrganizationUUID == uuid.Nil {
		return uuid.Nil, errors.New("the API named no organization for the API key")
	}
	return reply.OrganizationUUID, nil
}

// keyOrganizationURL is the route under baseURL, which must be an absolute
// HTTPS URL such as the inference API's, or HTTP on a loopback host.
func keyOrganizationURL(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname()))) {
		return "", fmt.Errorf("%w %q: must be an absolute https URL", transport.ErrInvalidBaseURL, baseURL)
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
