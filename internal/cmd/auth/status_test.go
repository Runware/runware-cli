package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gorilla/websocket"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/config"
	"github.com/spf13/cobra"
)

const (
	validKey          = "valid-key"
	invalidKey        = "invalid-key"
	inferenceOnlyKey  = "inference-only-key"
	serverlessOnlyKey = "serverless-only-key"

	invalidKeyReply   = `{"errors":[{"code":"invalidApiKey","message":"invalid key"}]}`
	serverErrorReply  = `{"errors":[{"code":"internalServerError","message":"boom"}]}`
	pongReply         = `{"data":[{"taskType":"ping","pong":true}]}`
	wsAuthReply       = `{"data":[{"taskType":"authentication","connectionSessionUUID":"session"}]}`
	wsAuthNoSessReply = `{"data":[{"taskType":"authentication"}]}`

	regionsPath           = "/v1/regions"
	regionsReply          = `{"data":[]}`
	unauthorizedProblem   = `{"type":"about:blank","title":"Unauthorized","status":401,"detail":"invalid key"}`
	scopeForbiddenProblem = `{"type":"https://docs.runware.ai/serverless/errors#scope-forbidden","title":"Forbidden","status":403,"detail":"This API key does not have the serverless scope"}`
	serverErrorProblem    = `{"type":"about:blank","title":"Internal Server Error","status":500,"detail":"boom"}`
)

// inferenceKeys and serverlessKeys are the keys each API accepts.
var (
	inferenceKeys = map[string]struct{}{
		validKey:         {},
		inferenceOnlyKey: {},
	}
	serverlessKeys = map[string]struct{}{
		validKey:          {},
		serverlessOnlyKey: {},
	}
)

func accepts(keys map[string]struct{}, key string) bool {
	_, ok := keys[key]
	return ok
}

// Statuses as auth status prints them. They repeat the production values
// rather than reuse them, otherwise a changed value would still pass.
const (
	printedNotConfigured = "not configured"
	printedValid         = "valid"
	printedInvalid       = "invalid"
	printedUnreachable   = "unreachable"
	printedError         = "error"
	printedInference     = "inference"
	printedServerless    = "serverless"
)

// fakeAPI answers ping over exactly one transport, accepting the keys in
// inferenceKeys, and the Serverless regions call over HTTP, accepting the keys
// in serverlessKeys.
type fakeAPI struct {
	upgrader websocket.Upgrader
	// scheme is the only transport this fake speaks; the other one is refused.
	scheme string
	// broken makes the API accept the key but answer unusably: HTTP 500, or a
	// WebSocket auth reply with no connectionSessionUUID.
	broken bool
	// onPing, when set, runs as the ping arrives, and the ping is never answered.
	onPing func()
	// pingFails makes the inference API answer every ping with HTTP 500, before it looks at the key.
	pingFails bool
	// regionsAsked records that the Serverless API was asked.
	regionsAsked bool
	// regionsFail makes the Serverless API answer with HTTP 500.
	regionsFail bool
	// regionsHang makes the Serverless API never answer the regions call.
	regionsHang bool
	// regionsDelay holds the regions call's answer back this long.
	regionsDelay time.Duration
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == regionsPath {
		f.serveRegions(w, r)
		return
	}
	if websocket.IsWebSocketUpgrade(r) {
		if f.scheme != transport.SchemeWS {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.serveWS(w, r)
		return
	}
	if f.scheme != transport.SchemeHTTP {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.pingFails {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(serverErrorReply))
		return
	}
	if !accepts(inferenceKeys, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(invalidKeyReply))
		return
	}
	if f.broken {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(serverErrorReply))
		return
	}
	if f.onPing != nil {
		// Reading the body first lets the server see the client go away;
		// otherwise httptest.Server.Close blocks on this handler.
		_, _ = io.Copy(io.Discard, r.Body)
		f.onPing()
		<-r.Context().Done()
		return
	}
	_, _ = w.Write([]byte(pongReply))
}

// serveRegions answers the Serverless API's regions call.
func (f *fakeAPI) serveRegions(w http.ResponseWriter, r *http.Request) {
	f.regionsAsked = true
	if f.regionsHang {
		<-r.Context().Done()
		return
	}
	if f.regionsDelay > 0 {
		select {
		case <-time.After(f.regionsDelay):
		case <-r.Context().Done():
			return
		}
	}
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	w.Header().Set("Content-Type", "application/problem+json")
	switch {
	case f.broken || f.regionsFail:
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(serverErrorProblem))
	case accepts(serverlessKeys, key):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(regionsReply))
	case accepts(inferenceKeys, key):
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(scopeForbiddenProblem))
	default:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(unauthorizedProblem))
	}
}

type wsAuthFrame struct {
	APIKey string `json:"apiKey"`
}

func (f *fakeAPI) serveWS(w http.ResponseWriter, r *http.Request) {
	conn, err := f.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close() //nolint:errcheck

	var auth []wsAuthFrame
	if err := conn.ReadJSON(&auth); err != nil || len(auth) == 0 {
		return
	}
	if !accepts(inferenceKeys, auth[0].APIKey) {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(invalidKeyReply))
		return
	}
	if f.broken {
		_ = conn.WriteMessage(websocket.TextMessage, []byte(wsAuthNoSessReply))
		return
	}
	_ = conn.WriteMessage(websocket.TextMessage, []byte(wsAuthReply))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if f.onPing != nil {
			f.onPing()
			continue
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(pongReply))
	}
}

// apiState is how the API behaves for a test case.
type apiState int

const (
	apiHealthy apiState = iota
	apiBroken
	apiDown
	apiURLMalformed
)

func TestStatus_ReportsKeyState(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()

	cases := []struct {
		name       string
		transport  string
		key        string
		api        apiState
		wantStatus string
		wantAccess []string
	}{
		{
			name:       "no key configured",
			transport:  transport.SchemeWS,
			key:        "",
			api:        apiHealthy,
			wantStatus: printedNotConfigured,
		},
		{
			name:       "valid key over http",
			transport:  transport.SchemeHTTP,
			key:        validKey,
			api:        apiHealthy,
			wantStatus: printedValid,
			wantAccess: []string{printedInference, printedServerless},
		},
		{
			name:       "valid key over websocket",
			transport:  transport.SchemeWS,
			key:        validKey,
			api:        apiHealthy,
			wantStatus: printedValid,
			wantAccess: []string{printedInference, printedServerless},
		},
		{
			name:       "serverless-only key over http",
			transport:  transport.SchemeHTTP,
			key:        serverlessOnlyKey,
			api:        apiHealthy,
			wantStatus: printedValid,
			wantAccess: []string{printedServerless},
		},
		{
			name:       "serverless-only key over websocket",
			transport:  transport.SchemeWS,
			key:        serverlessOnlyKey,
			api:        apiHealthy,
			wantStatus: printedValid,
			wantAccess: []string{printedServerless},
		},
		{
			name:       "inference-only key over http",
			transport:  transport.SchemeHTTP,
			key:        inferenceOnlyKey,
			api:        apiHealthy,
			wantStatus: printedValid,
			wantAccess: []string{printedInference},
		},
		{
			name:       "invalid key over http",
			transport:  transport.SchemeHTTP,
			key:        invalidKey,
			api:        apiHealthy,
			wantStatus: printedInvalid,
		},
		{
			name:       "invalid key over websocket",
			transport:  transport.SchemeWS,
			key:        invalidKey,
			api:        apiHealthy,
			wantStatus: printedInvalid,
		},
		{
			name:       "accepted key but server error over http",
			transport:  transport.SchemeHTTP,
			key:        validKey,
			api:        apiBroken,
			wantStatus: printedError,
		},
		{
			name:       "accepted key but no session id over websocket",
			transport:  transport.SchemeWS,
			key:        validKey,
			api:        apiBroken,
			wantStatus: printedError,
		},
		{
			name:       "api down over http",
			transport:  transport.SchemeHTTP,
			key:        validKey,
			api:        apiDown,
			wantStatus: printedUnreachable,
		},
		{
			name:       "api down over websocket",
			transport:  transport.SchemeWS,
			key:        validKey,
			api:        apiDown,
			wantStatus: printedUnreachable,
		},
		{
			name:       "malformed api url over http",
			transport:  transport.SchemeHTTP,
			key:        validKey,
			api:        apiURLMalformed,
			wantStatus: printedError,
		},
		{
			name:       "malformed api url over websocket",
			transport:  transport.SchemeWS,
			key:        validKey,
			api:        apiURLMalformed,
			wantStatus: printedError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiURL := down.URL
			switch tc.api {
			case apiDown:
			case apiURLMalformed:
				apiURL = "htps://api.runware.ai/v1"
			default:
				api := httptest.NewServer(&fakeAPI{
					scheme: tc.transport,
					broken: tc.api == apiBroken,
				})
				defer api.Close()
				apiURL = api.URL
			}
			useAPI(t, tc.key, apiURL)

			got, err := runStatus(context.Background(), t, tc.transport)

			if err != nil {
				t.Fatalf("auth status: %v", err)
			}
			if string(got.Status) != tc.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tc.wantStatus)
			}
			if tc.wantAccess != nil && !slices.Equal(got.Access, tc.wantAccess) {
				t.Errorf("access = %v, want %v", got.Access, tc.wantAccess)
			}
		})
	}
}

// TestStatus_LeavesOutAccessWithoutAServerlessVerdict: when the Serverless
// API fails, the key's access is unknown, not "inference" alone.
func TestStatus_LeavesOutAccessWithoutAServerlessVerdict(t *testing.T) {
	api := httptest.NewServer(&fakeAPI{
		scheme:      transport.SchemeHTTP,
		regionsFail: true,
	})
	defer api.Close()
	useAPI(t, validKey, api.URL)

	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if string(got.Status) != printedValid || len(got.Access) != 0 {
		t.Errorf("status = %q, access = %v; want valid and no access", got.Status, got.Access)
	}
}

// TestStatus_ASlowServerlessAPIDoesNotHoldUpAnAcceptedKey: once the inference
// API accepted the key, the Serverless API only fills in its access, so a
// Serverless API that does not answer leaves the access out within
// accessCheckTimeout instead of holding up the status.
func TestStatus_ASlowServerlessAPIDoesNotHoldUpAnAcceptedKey(t *testing.T) {
	old := accessCheckTimeout
	accessCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { accessCheckTimeout = old })
	api := httptest.NewServer(&fakeAPI{
		scheme:      transport.SchemeHTTP,
		regionsHang: true,
	})
	defer api.Close()
	useAPI(t, validKey, api.URL)

	start := time.Now()
	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if string(got.Status) != printedValid || len(got.Access) != 0 {
		t.Errorf("status = %q, access = %v; want valid and no access", got.Status, got.Access)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("auth status took %s with a Serverless API that does not answer", elapsed)
	}
}

// TestStatus_ASlowServerlessAPIStillDecidesARefusedKey: the access bound
// applies only after the inference API accepted the key. A key it refused is
// still settled by the Serverless API, however long that takes.
func TestStatus_ASlowServerlessAPIStillDecidesARefusedKey(t *testing.T) {
	old := accessCheckTimeout
	accessCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { accessCheckTimeout = old })
	api := httptest.NewServer(&fakeAPI{
		scheme:       transport.SchemeHTTP,
		regionsDelay: 300 * time.Millisecond,
	})
	defer api.Close()
	useAPI(t, serverlessOnlyKey, api.URL)

	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if string(got.Status) != printedValid || !slices.Equal(got.Access, []string{printedServerless}) {
		t.Errorf("status = %q, access = %v; want valid with serverless access", got.Status, got.Access)
	}
}

// TestStatus_ARefusalIsNotConfirmedWhenServerlessFails: a key the inference
// API refuses is not reported invalid while the Serverless API, which may
// accept it, fails without a verdict.
func TestStatus_ARefusalIsNotConfirmedWhenServerlessFails(t *testing.T) {
	api := httptest.NewServer(&fakeAPI{
		scheme:      transport.SchemeHTTP,
		regionsFail: true,
	})
	defer api.Close()
	useAPI(t, serverlessOnlyKey, api.URL)

	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if string(got.Status) != printedError {
		t.Errorf("status = %q, want %q", got.Status, printedError)
	}
}

// TestStatus_AnInferenceFailureIsReportedNotSettledByServerless: a server
// error from the inference API is the status, and the Serverless API is not
// asked to accept the key instead.
func TestStatus_AnInferenceFailureIsReportedNotSettledByServerless(t *testing.T) {
	fake := &fakeAPI{
		scheme:    transport.SchemeHTTP,
		pingFails: true,
	}
	api := httptest.NewServer(fake)
	defer api.Close()
	useAPI(t, serverlessOnlyKey, api.URL)

	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if string(got.Status) != printedError || len(got.Access) != 0 || fake.regionsAsked {
		t.Errorf("status = %q, access = %v, Serverless asked = %t; want error, no access, not asked", got.Status, got.Access, fake.regionsAsked)
	}
}

func TestStatus_ShowsOnlyTheLastFourCharactersOfTheKey(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	useAPI(t, "abcdEFGHijklMNOPqrstUVWXyz0123456", down.URL)

	got, err := runStatus(context.Background(), t, transport.SchemeHTTP)

	if err != nil {
		t.Fatalf("auth status: %v", err)
	}
	if want := config.MaskedKeySuffix + "3456"; got.APIKey != want {
		t.Errorf("api_key = %q, want %q", got.APIKey, want)
	}
}

func TestStatus_CancelFailsInsteadOfReportingAStatus(t *testing.T) {
	cases := []struct {
		name         string
		transport    string
		cancelOnPing bool
	}{
		{
			name:         "before the check over http",
			transport:    transport.SchemeHTTP,
			cancelOnPing: false,
		},
		{
			name:         "before the check over websocket",
			transport:    transport.SchemeWS,
			cancelOnPing: false,
		},
		{
			name:         "during the check over http",
			transport:    transport.SchemeHTTP,
			cancelOnPing: true,
		},
		{
			name:         "during the check over websocket",
			transport:    transport.SchemeWS,
			cancelOnPing: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fake := &fakeAPI{scheme: tc.transport}
			if tc.cancelOnPing {
				fake.onPing = cancel
			} else {
				cancel()
			}
			api := httptest.NewServer(fake)
			defer api.Close()
			useAPI(t, validKey, api.URL)

			_, err := runStatus(ctx, t, tc.transport)

			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
		})
	}
}

// useAPI points the CLI at apiURL with key as the configured API key.
func useAPI(t *testing.T, key, apiURL string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RUNWARE_API_KEY", key)
	t.Setenv("RUNWARE_BASE_URL", apiURL)
	t.Setenv("RUNWARE_WS_BASE_URL", "ws"+strings.TrimPrefix(apiURL, "http"))
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", apiURL)
}

func runStatus(ctx context.Context, t *testing.T, transportScheme string) (authStatusResult, error) {
	t.Helper()
	root := &cobra.Command{Use: "runware"}
	root.PersistentFlags().String("format", "json", "")
	root.PersistentFlags().String("transport", transportScheme, "")
	root.AddCommand(newStatusCmd(log.New(io.Discard)))
	root.SetArgs([]string{"status"})

	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close() //nolint:errcheck
	old := os.Stdout
	os.Stdout = stdout
	t.Cleanup(func() { os.Stdout = old })
	execErr := root.ExecuteContext(ctx)
	os.Stdout = old
	if execErr != nil {
		return authStatusResult{}, execErr
	}

	b, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	var got authStatusResult
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	return got, nil
}

// TestStatus_PrintsAccessUnderItsName: the table has an Access row and the
// JSON an "access" member only when the access is known.
func TestStatus_PrintsAccessUnderItsName(t *testing.T) {
	known := authStatusResult{APIKey: "****abcd", Status: statusValid, Access: []string{printedInference, printedServerless}}
	if rows := known.Rows(); len(rows) != 3 || rows[2][0] != "Access" || rows[2][1] != "inference, serverless" {
		t.Errorf("rows = %v, want an Access row listing inference, serverless", rows)
	}
	b, err := json.Marshal(known)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"access":["inference","serverless"]`) {
		t.Errorf("JSON = %s, want an access member", b)
	}

	unknown := authStatusResult{APIKey: "****abcd", Status: statusValid}
	if rows := unknown.Rows(); len(rows) != 2 {
		t.Errorf("rows = %v, want no Access row", rows)
	}
	if b, _ := json.Marshal(unknown); strings.Contains(string(b), "access") {
		t.Errorf("JSON = %s, want no access member", b)
	}
}
