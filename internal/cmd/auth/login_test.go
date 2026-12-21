package auth

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/charmbracelet/log"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/config"
	"github.com/spf13/cobra"
)

func TestLogin_SavesAKeyEitherAPIAccepts(t *testing.T) {
	for _, key := range []string{validKey, inferenceOnlyKey, serverlessOnlyKey} {
		t.Run(key, func(t *testing.T) {
			api := httptest.NewServer(&fakeAPI{scheme: transport.SchemeHTTP})
			defer api.Close()
			useAPI(t, "", api.URL)

			err := runLogin(t, key)

			if err != nil {
				t.Fatalf("auth login: %v", err)
			}
			if got := config.Get().APIKey; got != key {
				t.Errorf("saved key = %q, want %q", got, key)
			}
		})
	}
}

func TestLogin_RefusesAKeyNeitherAPIAccepts(t *testing.T) {
	api := httptest.NewServer(&fakeAPI{scheme: transport.SchemeHTTP})
	defer api.Close()
	useAPI(t, "", api.URL)

	err := runLogin(t, invalidKey)

	if !transport.IsAuthError(err) {
		t.Fatalf("err = %v, want the API's refusal", err)
	}
	if got := config.Get().APIKey; got != "" {
		t.Errorf("saved key = %q, want none", got)
	}
}

// TestLogin_AnInferenceFailureIsNotSettledByServerless: an inference API that
// fails without a verdict fails login, even for a key the Serverless API would
// accept, and the Serverless API is not asked.
func TestLogin_AnInferenceFailureIsNotSettledByServerless(t *testing.T) {
	fake := &fakeAPI{
		scheme:    transport.SchemeHTTP,
		pingFails: true,
	}
	api := httptest.NewServer(fake)
	defer api.Close()
	useAPI(t, "", api.URL)

	err := runLogin(t, serverlessOnlyKey)

	if err == nil || transport.IsAuthError(err) {
		t.Fatalf("err = %v, want the inference API's failure", err)
	}
	if fake.regionsAsked {
		t.Error("the Serverless API was asked")
	}
	if got := config.Get().APIKey; got != "" {
		t.Errorf("saved key = %q, want none", got)
	}
}

func runLogin(t *testing.T, key string) error {
	t.Helper()
	if err := config.Init(); err != nil {
		t.Fatal(err)
	}
	root := &cobra.Command{Use: "runware"}
	root.AddCommand(newLoginCmd(log.New(io.Discard)))
	root.SetArgs([]string{"login", "--key", key})
	return root.ExecuteContext(t.Context())
}
