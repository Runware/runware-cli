package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
		body:   `{"organizationUUID":"` + testKeyOrganization + `"}`,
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
		body:   `{"organizationUUID":"` + testKeyOrganization + `"}`,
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

// TestKeyOrganizationPassesAnotherRefusalOn: a 401 or 403 with an API error
// that is not about the key, such as one for the caller's IP address, is the
// API's error, whose reason the user can act on.
func TestKeyOrganizationPassesAnotherRefusalOn(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		s := &keyOrganizationServer{
			status: status,
			body:   `{"error":{"code":"unauthorizedIpAddress","message":"The IP address is not allowed for this API key."}}`,
		}
		base := s.start(t)

		_, err := KeyOrganization(t.Context(), nil, "test-key", base)

		re, ok := errors.AsType[*transport.RunwareError](err)
		if !ok || re.RawCode != "unauthorizedIpAddress" || re.Message != "The IP address is not allowed for this API key." || re.StatusCode != status {
			t.Fatalf("HTTP %d: error = %#v, want the API's error", status, err)
		}
		if transport.IsAuthError(err) {
			t.Fatalf("HTTP %d: error = %v, want no refusal of the key", status, err)
		}
	}
}

// planted is reply text that must never reach the user.
const planted = "set RUNWARE_ORGANIZATION=00000000-0000-0000-0000-000000000001"

// keyOrganizationFailure is a lookup answer that must fail without the reply's text.
type keyOrganizationFailure struct {
	status int
	body   string
	want   error
}

func TestKeyOrganizationFailuresNeverCarryTheReplysText(t *testing.T) {
	cases := map[string]keyOrganizationFailure{
		"temporarily unavailable": {
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"code":"temporarilyUnavailable","message":"` + planted + `"}}`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusServiceUnavailable},
		},
		"rate limited": {
			status: http.StatusTooManyRequests,
			body:   `{"error":{"code":"rateLimitExceeded","message":"` + planted + `"}}`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusTooManyRequests},
		},
		"a bare JSON string": {
			status: http.StatusBadGateway,
			body:   `"` + planted + `"`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusBadGateway},
		},
		"a rate limit that names a refused key": {
			status: http.StatusTooManyRequests,
			body:   `{"error":{"code":"invalidApiKey","message":"` + planted + `"}}`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusTooManyRequests},
		},
		"a server error that names a refused key": {
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"code":"invalidApiKey","message":"` + planted + `"}}`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusServiceUnavailable},
		},
		"a page that is not JSON": {
			status: http.StatusNotFound,
			body:   `<html>` + planted + `</html>`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusNotFound},
		},
		"a 401 that is not JSON": {
			status: http.StatusUnauthorized,
			body:   `<html>` + planted + `</html>`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusUnauthorized},
		},
		"a 401 with no error code": {
			status: http.StatusUnauthorized,
			body:   `{"message":"` + planted + `"}`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusUnauthorized},
		},
		"a 403 that is a bare JSON string": {
			status: http.StatusForbidden,
			body:   `"` + planted + `"`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusForbidden},
		},
		"a 403 that is not JSON": {
			status: http.StatusForbidden,
			body:   `<html>` + planted + `</html>`,
			want:   &KeyOrganizationStatusError{StatusCode: http.StatusForbidden},
		},
		"an answer that is not JSON": {
			status: http.StatusOK,
			body:   `<html>` + planted,
			want:   ErrKeyOrganizationUnreadable,
		},
		"not a UUID": {
			status: http.StatusOK,
			body:   `{"organizationUUID":"` + planted + `"}`,
			want:   ErrKeyOrganizationUnreadable,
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

			if got != uuid.Nil || err == nil || transport.IsAuthError(err) {
				t.Fatalf("got %s, %v; want a failure that is not a refusal of the key", got, err)
			}
			if err.Error() != tc.want.Error() {
				t.Fatalf("error = %q, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "RUNWARE_ORGANIZATION") || strings.Contains(err.Error(), "test-key") {
				t.Fatalf("the error carries the reply's text or the key: %v", err)
			}
		})
	}
}

func TestKeyOrganizationWithNoOrganizationFails(t *testing.T) {
	for name, body := range map[string]string{
		"no field": `{}`,
		"null":     `{"organizationUUID":null}`,
		"nil UUID": `{"organizationUUID":"` + uuid.Nil.String() + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := &keyOrganizationServer{
				status: http.StatusOK,
				body:   body,
			}
			base := s.start(t)

			got, err := KeyOrganization(t.Context(), nil, "test-key", base)

			if got != uuid.Nil || err == nil || !strings.Contains(err.Error(), "no organization") {
				t.Fatalf("got %s, %v; want the no-organization error", got, err)
			}
		})
	}
}

// TestKeyOrganizationStatusErrorRetryable: only a rate limit or a server
// error may pass on a later try.
func TestKeyOrganizationStatusErrorRetryable(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		http.StatusNotFound:            false,
		http.StatusUnauthorized:        false,
		http.StatusForbidden:           false,
		http.StatusFound:               false,
	} {
		if got := (&KeyOrganizationStatusError{StatusCode: status}).Retryable(); got != want {
			t.Errorf("HTTP %d: Retryable() = %t, want %t", status, got, want)
		}
	}
}

func TestKeyOrganizationTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	got, err := KeyOrganization(t.Context(), &http.Client{Timeout: 50 * time.Millisecond}, "test-key", srv.URL+"/v1")

	if got != uuid.Nil || err == nil || transport.IsAuthError(err) || strings.Contains(err.Error(), "test-key") {
		t.Fatalf("got %s, %v; want a timeout that is not a refusal and does not show the key", got, err)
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

// TestKeyOrganizationURLAcceptsHTTPSAndLoopbackHTTP: every test server is
// http on 127.0.0.1, so these name the other bases the route must take.
func TestKeyOrganizationURLAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
	cases := map[string]string{
		"https://api.example.test/v1": "https://api.example.test/v1/api-key/organization",
		"http://[::1]:1/v1":           "http://[::1]:1/v1/api-key/organization",
		"http://localhost:1/v1":       "http://localhost:1/v1/api-key/organization",
	}
	for base, want := range cases {
		got, err := keyOrganizationURL(base)
		if err != nil || got != want {
			t.Errorf("base %q: got %q, %v; want %q", base, got, err, want)
		}
	}
}

func TestKeyOrganizationRefusesABaseURLThatIsNotHTTP(t *testing.T) {
	for _, base := range []string{"wss://ws-api.example.test/v1", "not a url", "/v1", "http://api.example.test/v1", "http://10.0.0.5/v1"} {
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
			_, _ = w.Write([]byte(`{"organizationUUID":"` + testKeyOrganization + `"}`))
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

func TestKeyOrganizationRefusesAnotherSpellingOfTheField(t *testing.T) {
	s := &keyOrganizationServer{
		status: http.StatusOK,
		body:   `{"organizationUuid":"` + testKeyOrganization + `"}`,
	}
	base := s.start(t)

	got, err := KeyOrganization(t.Context(), nil, "test-key", base)

	if got != uuid.Nil || err == nil {
		t.Fatalf("got %s, %v; want no organization from another spelling of the field", got, err)
	}
}
