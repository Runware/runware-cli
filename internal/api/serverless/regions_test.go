package serverless

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/runware/runware-cli/internal/api/transport"
)

func TestListRegionsErrors(t *testing.T) {
	if _, err := NewClient("", "https://example.invalid", nil).ListRegions(context.Background()); !errors.Is(err, transport.ErrNoAPIKey) {
		t.Fatalf("missing key: %v", err)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"title":"Refused","detail":"region list unavailable"}`)
			}))
			defer srv.Close()
			_, err := NewClient("test-key", srv.URL, nil).ListRegions(context.Background())
			var re *transport.RunwareError
			if !errors.As(err, &re) || !strings.Contains(err.Error(), "region list unavailable") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
