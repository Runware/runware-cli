package serverless

import (
	"testing"

	"github.com/runware/runware-cli/internal/config"
)

// otherBaseURL is a Runware API base URL other than the production one.
const otherBaseURL = "https://api.example.test/v1"

// TestKeyOrganizationBaseURLPairsProductionWithProduction: a statement of the
// production serverless API is checked against the production Runware API's
// answer, whatever the Runware API base URL says.
func TestKeyOrganizationBaseURLPairsProductionWithProduction(t *testing.T) {
	cases := map[string]struct {
		serverless string
		base       string
		want       string
	}{
		"production serverless, other base": {
			serverless: config.DefaultServerlessBaseURL,
			base:       otherBaseURL,
			want:       config.DefaultBaseURL,
		},
		"unparseable serverless counts as production": {
			serverless: "::",
			base:       otherBaseURL,
			want:       config.DefaultBaseURL,
		},
		"another serverless, configured base": {
			serverless: "https://api.serverless.example.test",
			base:       otherBaseURL,
			want:       otherBaseURL,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := keyOrganizationBaseURL(tc.serverless, tc.base); got != tc.want {
				t.Fatalf("base = %q, want %q", got, tc.want)
			}
		})
	}
}
