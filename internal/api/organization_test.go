package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
)

const testKeyOrganization = "00000000-0000-4000-8000-0000000000a1"

// keyOrganizationServer answers GET /v1/api-key/organization with status and
// body, and records the request it got.
type keyOrganizationServer struct {
	status int
	body   string
	got    *http.Request
}

func (s *keyOrganizationServer) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.got = r
		if r.URL.Path != "/v1/api-key/organization" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func TestKeyOrganizationReturnsTheKeysOrganization(t *testing.T) {
	s := &keyOrganizationServer{
		status: http.StatusOK,
		body:   `{"organizationUuid":"` + testKeyOrganization + `"}`,
	}
	base := s.start(t)

	got, err := KeyOrganization(t.Context(), nil, "test-key", base)

	if err != nil {
		t.Fatal(err)
	}
	if got != uuid.MustParse(testKeyOrganization) {
		t.Fatalf("organization = %s, want %s", got, testKeyOrganization)
	}
	if s.got.Method != http.MethodGet || s.got.Header.Get("Authorization") != "Bearer test-key" || s.got.URL.RawQuery != "" {
		t.Fatalf("request = %s %s with authorization %q, want a GET with the key as bearer and nothing in the URL",
			s.got.Method, s.got.URL, s.got.Header.Get("Authorization"))
	}
}

func TestKeyOrganizationAcceptsABaseURLWithATrailingSlash(t *testing.T) {
	s := &keyOrganizationServer{
		status: http.StatusOK,
		body:   `{"organizationUuid":"` + testKeyOrganization + `"}`,
	}
	base := s.start(t)

	if _, err := KeyOrganization(t.Context(), nil, "test-key", base+"/"); err != nil {
		t.Fatal(err)
	}
}

func TestKeyOrganizationRefusedKeyIsAnAuthError(t *testing.T) {
	s := &keyOrganizationServer{
		status: http.StatusUnauthorized,
		body:   `{"error":{"code":"invalidApiKey","message":"Invalid API key."}}`,
	}
	base := s.start(t)

	_, err := KeyOrganization(t.Context(), nil, "test-key", base)

	if !transport.IsAuthError(err) {
		t.Fatalf("error = %v, want an auth error", err)
	}
}

func TestKeyOrganizationFailures(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		check  func(error) bool
	}{
		"temporarily unavailable": {
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"code":"temporarilyUnavailable","message":"retry"}}`,
			check:  func(err error) bool { _, ok := errors.AsType[*transport.RunwareError](err); return ok },
		},
		"a page that is not JSON": {
			status: http.StatusNotFound,
			body:   `<html>not found</html>`,
			check:  func(err error) bool { _, ok := errors.AsType[*transport.UnreadableReplyError](err); return ok },
		},
		"an answer that is not JSON": {
			status: http.StatusOK,
			body:   `<html>`,
			check:  func(err error) bool { _, ok := errors.AsType[*transport.UnreadableReplyError](err); return ok },
		},
		"no organization": {
			status: http.StatusOK,
			body:   `{}`,
			check:  func(err error) bool { return strings.Contains(err.Error(), "no organization") },
		},
		"not a UUID": {
			status: http.StatusOK,
			body:   `{"organizationUuid":"x"}`,
			check:  func(err error) bool { _, ok := errors.AsType[*transport.UnreadableReplyError](err); return ok },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := &keyOrganizationServer{
				status: tc.status,
				body:   tc.body,
			}
			base := s.start(t)

			got, err := KeyOrganization(t.Context(), nil, "test-key", base)

			if err == nil || got != uuid.Nil || transport.IsAuthError(err) || !tc.check(err) {
				t.Fatalf("got %s, %v; want an error of the expected kind and no organization", got, err)
			}
			if strings.Contains(err.Error(), "test-key") {
				t.Fatalf("the error shows the API key: %v", err)
			}
		})
	}
}

func TestKeyOrganizationWithoutAKeySendsNothing(t *testing.T) {
	s := &keyOrganizationServer{
		status: http.StatusOK,
	}
	base := s.start(t)

	_, err := KeyOrganization(t.Context(), nil, "", base)

	if !errors.Is(err, transport.ErrNoAPIKey) || s.got != nil {
		t.Fatalf("error = %v, request sent = %t; want ErrNoAPIKey and no request", err, s.got != nil)
	}
}

func TestKeyOrganizationRefusesABaseURLThatIsNotHTTP(t *testing.T) {
	for _, base := range []string{"wss://ws-api.example.test/v1", "not a url", "/v1", "http://api.example.test/v1"} {
		if _, err := KeyOrganization(t.Context(), nil, "test-key", base); !errors.Is(err, transport.ErrInvalidBaseURL) {
			t.Errorf("base %q: error = %v, want ErrInvalidBaseURL", base, err)
		}
	}
}

func TestKeyOrganizationDoesNotFollowARedirect(t *testing.T) {
	var elsewhere bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/api-key/organization" {
			elsewhere = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"organizationUuid":"` + testKeyOrganization + `"}`))
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	got, err := KeyOrganization(t.Context(), nil, "test-key", srv.URL+"/v1")

	if err == nil || got != uuid.Nil || elsewhere {
		t.Fatalf("got %s, %v, followed = %t; want an error and no request to the redirect target", got, err, elsewhere)
	}
}
