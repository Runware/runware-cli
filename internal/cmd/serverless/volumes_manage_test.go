package serverless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const (
	testVolumesGroup      = "volumes"
	testVolumesPath       = "/v1/volumes"
	testSharedVolumePath  = testVolumesPath + "/" + testVolume
	testVolumeRefsPath    = testSharedVolumePath + "/references"
	testVolumeFilesPath   = testSharedVolumePath + "/files"
	testVolumeSettings    = "/v1/volumes-settings"
	testVolumeDigest      = "9f2c4e1a7b3d5f8e0c6a2b4d1e3f5a7c9b0d2e4f6a8c1b3d5e7f9a0c2e4b6d8f"
	testOtherDigest       = "0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b6a7f8e9d0c1b2a3f4e5d6c7b8a9f0e1d"
	testFormatJSON        = "json"
	testFormatYAML        = "yaml"
	testConfirmParam      = "confirmRollbackLoss"
	testEnvironmentParam  = "environment"
	testReferencesCommand = "references"
	testFilesCommand      = "files"
	testCreateCommand     = "create"
	testVolumeID          = "6a1f0d6e-5c1b-4f69-9a39-0f4c1c8b2d11"
	testVolumeIDParam     = "volumeId"
	// testVolumeFileListAttempts is how often the client reads a Volume's
	// files before it gives up on a list that keeps changing.
	testVolumeFileListAttempts = 3

	testVolumeBody = `{
		"id":"` + testVolumeID + `",
		"name":"model-weights",
		"environment":"production",
		"description":"Model weights",
		"status":"live",
		"logicalBytes":10604643268,
		"fileCount":2,
		"manifestSha256":"` + testVolumeDigest + `",
		"createdAt":"2026-11-02T10:00:00Z",
		"updatedAt":"2026-11-02T12:30:00Z"
	}`
	testSecondVolumeBody = `{
		"id":"0b7e4c2a-9d3f-4e51-8c6a-2f1d0e9b7a44",
		"name":"reference-data",
		"environment":"production",
		"status":"live",
		"logicalBytes":0,
		"fileCount":0,
		"createdAt":"2026-11-01T09:00:00Z",
		"updatedAt":"2026-11-01T09:00:00Z"
	}`
	testNoReferences                 = `{"blocking":[],"rollbackTargets":[]}`
	testTwoRollbackReferences        = `{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"},{"appId":"img-gen","appVersionNumber":4,"kind":"rollback-target"}]}`
	testRetryAfterRelease            = "retry after the API release that adds it"
	testBlockingReferences           = `{"blocking":[{"appId":"img-gen","appVersionNumber":7,"kind":"current-app-version"}],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"}]}`
	testRollbackReferences           = `{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"}]}`
	testSettingsEnabled              = `{"available":true,"limits":{"maxStoredBytes":1099511627776,"maxFileBytes":268435456000,"maxFilesPerVolume":100000,"maxMountedBytesPerAppVersion":536870912000,"uploadSessionTtlSeconds":86400},"usage":{"storedBytes":12884901888}}`
	testSettingsDisabledWithUsage    = `{"available":false,"limits":{"maxStoredBytes":1099511627776,"maxFileBytes":268435456000,"maxFilesPerVolume":100000,"maxMountedBytesPerAppVersion":268435456000,"uploadSessionTtlSeconds":86400},"usage":{"storedBytes":0}}`
	testSettingsDisabled             = `{"available":false,"limits":{"maxStoredBytes":1099511627776,"maxFileBytes":268435456000,"maxFilesPerVolume":100000,"maxMountedBytesPerAppVersion":268435456000,"uploadSessionTtlSeconds":86400}}`
	testNotImplemented               = `{"type":"https://docs.runware.ai/serverless/errors#not-implemented","title":"Not Implemented","status":501,"detail":"Not Implemented"}`
	testNoRoute                      = `{"type":"https://docs.runware.ai/serverless/errors#not-found","title":"Not Found","status":404,"detail":"no route matches the request path"}`
	testEnvironmentNotFound          = `{"type":"https://docs.runware.ai/serverless/errors#not-found","title":"Not Found","status":404,"detail":"environment not found"}`
	testVolumeNotFound               = `{"type":"https://docs.runware.ai/serverless/errors#not-found","title":"Not Found","status":404,"detail":"volume not found"}`
	testVolumeInUse                  = `{"type":"https://docs.runware.ai/serverless/errors#volume-in-use","title":"Conflict","status":409,"detail":"the Volume is in use; list its references to see where"}`
	testNameTaken                    = `{"type":"https://docs.runware.ai/serverless/errors#volume-name-taken","title":"Conflict","status":409,"detail":"a Volume named 'model-weights' already exists in this environment"}`
	testRollbackConfirmationRequired = `{"type":"https://docs.runware.ai/serverless/errors#volume-rollback-confirmation-required","title":"Conflict","status":409,"detail":"older app versions would lose their rollback; retry with confirmRollbackLoss=true"}`
)

// volumeRequest is one request the Volume stub received.
type volumeRequest struct {
	method string
	path   string
	query  url.Values
	body   string
}

// volumeAPI answers each "METHOD /path" with the next of its responses,
// repeating the last, and records every request.
type volumeAPI struct {
	t         *testing.T
	mu        sync.Mutex
	responses map[string][]stubResponse
	requests  []volumeRequest
}

// newVolumeAPI copies responses, so a table case can serve several runs.
func newVolumeAPI(t *testing.T, responses map[string][]stubResponse) *volumeAPI {
	queues := make(map[string][]stubResponse, len(responses))
	for key, queue := range responses {
		queues[key] = slices.Clone(queue)
	}
	return &volumeAPI{
		t:         t,
		responses: queues,
	}
}

func (a *volumeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		a.t.Error(err)
	}
	key := r.Method + " " + r.URL.Path
	a.mu.Lock()
	a.requests = append(a.requests, volumeRequest{
		method: r.Method,
		path:   r.URL.Path,
		query:  r.URL.Query(),
		body:   string(raw),
	})
	queue, ok := a.responses[key]
	var resp stubResponse
	if ok && len(queue) > 0 {
		resp = queue[0]
		if len(queue) > 1 {
			a.responses[key] = queue[1:]
		}
	}
	a.mu.Unlock()
	if !ok {
		a.t.Errorf("unexpected %s", key)
		writeNotFound(w)
		return
	}
	contentType := "application/json"
	if resp.status >= http.StatusBadRequest {
		contentType = "application/problem+json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.status)
	_, _ = io.WriteString(w, resp.body)
}

// sent returns the requests to method and path.
func (a *volumeAPI) sent(method, path string) []volumeRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []volumeRequest
	for _, r := range a.requests {
		if r.method == method && r.path == path {
			out = append(out, r)
		}
	}
	return out
}

func ok(body string) []stubResponse {
	return answer(http.StatusOK, body)
}

func answer(status int, body string) []stubResponse {
	return []stubResponse{
		{
			status: status,
			body:   body,
		},
	}
}

// volumesRun is what one volumes command did.
type volumesRun struct {
	stdout string
	stderr string
	err    error
}

// runVolumes runs `serverless volumes <args>` in format against api, with
// stdin answering prompts, and no default environment.
func runVolumes(t *testing.T, api *volumeAPI, format string, stdin io.Reader, args ...string) volumesRun {
	t.Helper()
	return runVolumesContext(context.Background(), t, api, format, stdin, args...)
}

// runVolumesContext is runVolumes under ctx, as an interrupt cancels it.
func runVolumesContext(ctx context.Context, t *testing.T, api *volumeAPI, format string, stdin io.Reader, args ...string) volumesRun {
	t.Helper()
	withoutDefaultEnvironment(t)
	srv := httptest.NewServer(api)
	defer srv.Close()
	t.Setenv("RUNWARE_API_KEY", "test-key")
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", srv.URL)

	cmd := NewCmd(log.New(io.Discard))
	cmd.PersistentFlags().String("format", format, "")
	var stderr bytes.Buffer
	cmd.SetOut(&stderr)
	cmd.SetErr(&stderr)
	cmd.SetIn(stdin)
	cmd.SetArgs(append([]string{testVolumesGroup}, args...))

	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	execErr := cmd.ExecuteContext(ctx)
	os.Stdout = old
	_ = f.Close()
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return volumesRun{
		stdout: string(out),
		stderr: stderr.String(),
		err:    execErr,
	}
}

func runVolumesTable(t *testing.T, api *volumeAPI, args ...string) volumesRun {
	t.Helper()
	return runVolumes(t, api, "", strings.NewReader(""), args...)
}

func requireOutput(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output missing %q:\n%s", w, out)
		}
	}
}

// requireRow fails unless one line of out has every string of want, so a
// label cannot pass with another row's value.
func requireRow(t *testing.T, out string, want ...string) {
	t.Helper()
	for line := range strings.SplitSeq(out, "\n") {
		if containsAll(line, want) {
			return
		}
	}
	t.Errorf("no line has all of %q:\n%s", want, out)
}

// refuteRow fails when a row of the table out starts with label, so a table
// cannot gain a row another command owns.
func refuteRow(t *testing.T, out, label string) {
	t.Helper()
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, "│ "), label) {
			t.Errorf("output has a %q row:\n%s", label, out)
			return
		}
	}
}

func containsAll(s string, want []string) bool {
	for _, w := range want {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

func requireErr(t *testing.T, run volumesRun, want ...string) {
	t.Helper()
	if run.err == nil {
		t.Fatalf("err = nil, want %q; stdout:\n%s", want, run.stdout)
	}
	if strings.Contains(run.err.Error(), "\n") {
		t.Errorf("err spans several lines: %q", run.err)
	}
	for _, w := range want {
		if !strings.Contains(run.err.Error(), w) {
			t.Errorf("err = %q, want %q", run.err, w)
		}
	}
}

func TestVolumesGroupIsVisibleAndExplainsTheLifecycle(t *testing.T) {
	cmd := newVolumesCmd(log.New(io.Discard))
	if cmd.Hidden {
		t.Fatal("the volumes group is hidden")
	}
	long := oneLine(cmd.Long)
	for _, want := range []string{"beta", "active organization has Shared Volumes", "volumes create", "volumes put", "deploy --mount", "read-only", "latest files when they start", "does not bring back older files", "volumes rm", "deploy --mount kind=cache"} {
		if !strings.Contains(long, want) {
			t.Errorf("group help missing %q", want)
		}
	}
	lower := strings.ToLower(long)
	for _, promise := range []string{"download", "version history", "delete a file", "delete files"} {
		if strings.Contains(lower, promise) {
			t.Errorf("group help promises %q", promise)
		}
	}
	for _, sub := range cmd.Commands() {
		if sub.Short == "" || sub.Long == "" || sub.Example == "" {
			t.Errorf("%s lacks help or an example", sub.Name())
		}
	}
}

func TestVolumesListFollowsEveryPage(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumesPath: {
			{
				status: http.StatusOK,
				body:   `{"data":[` + testVolumeBody + `],"nextCursor":"c1"}`,
			},
			{
				status: http.StatusOK,
				body:   `{"data":[` + testSecondVolumeBody + `],"nextCursor":null}`,
			},
		},
	})

	run := runVolumesTable(t, api, appHealthListCommand)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stdout, testVolume, "reference-data", "9.9 GiB", "6a1f0d6e ")
	if strings.Contains(run.stdout, "6a1f0d6e-5c1b") {
		t.Errorf("table shows a full id:\n%s", run.stdout)
	}
	sent := api.sent(http.MethodGet, testVolumesPath)
	if len(sent) != 2 || sent[1].query["cursor"][0] != "c1" || sent[0].query["limit"][0] != "100" {
		t.Fatalf("requests = %+v, want two pages of 100", sent)
	}
}

func TestVolumesListStopsOnARepeatedCursor(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumesPath: ok(`{"data":[],"nextCursor":"c1"}`),
	})

	run := runVolumesTable(t, api, appHealthListCommand)

	if run.err == nil || !strings.Contains(run.err.Error(), "same page cursor twice") {
		t.Fatalf("err = %v, want a repeated cursor error", run.err)
	}
}

func TestVolumesStructuredOutputIsTheAPIObject(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		responses map[string][]stubResponse
		key       string
		// items is how many entries data must hold, or 0 to skip the check.
		items int
	}{
		{
			name: appHealthListCommand,
			args: []string{appHealthListCommand},
			responses: map[string][]stubResponse{
				"GET " + testVolumesPath: {
					{
						status: http.StatusOK,
						body:   `{"data":[` + testVolumeBody + `],"nextCursor":"c1"}`,
					},
					{
						status: http.StatusOK,
						body:   `{"data":[` + testSecondVolumeBody + `]}`,
					},
				},
			},
			key:   "data",
			items: 2,
		},
		{
			name: appHealthShowCommand,
			args: []string{appHealthShowCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: ok(testVolumeBody),
			},
			key: "logicalBytes",
		},
		{
			name: "references",
			args: []string{testReferencesCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testVolumeRefsPath: ok(testBlockingReferences),
			},
			key: "rollbackTargets",
		},
		{
			name: "files",
			args: []string{testFilesCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testVolumeFilesPath: ok(`{"manifestSha256":"` + testVolumeDigest + `","data":[{"path":"a.bin","mode":292,"size":10,"sha256":"` + testOtherDigest + `"}]}`),
			},
			key: "manifestSha256",
		},
		{
			name: "settings",
			args: []string{"settings"},
			responses: map[string][]stubResponse{
				"GET " + testVolumeSettings: ok(testSettingsEnabled),
			},
			key: "limits",
		},
	}
	for _, tc := range cases {
		for _, format := range []string{testFormatJSON, testFormatYAML} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				api := newVolumeAPI(t, tc.responses)

				run := runVolumes(t, api, format, strings.NewReader(""), tc.args...)

				if run.err != nil {
					t.Fatal(run.err)
				}
				var got map[string]any
				var err error
				if format == testFormatJSON {
					err = json.Unmarshal([]byte(run.stdout), &got)
				} else {
					err = yaml.Unmarshal([]byte(run.stdout), &got)
				}
				if err != nil {
					t.Fatalf("decode: %v\n%s", err, run.stdout)
				}
				if _, ok := got[tc.key]; !ok {
					t.Fatalf("%s output lacks the API field %q:\n%s", format, tc.key, run.stdout)
				}
				if tc.items > 0 {
					data, isList := got["data"].([]any)
					if !isList || len(data) != tc.items {
						t.Fatalf("%s output data = %v, want %d items:\n%s", format, got["data"], tc.items, run.stdout)
					}
				}
				if _, ok := got["nextCursor"]; ok {
					t.Fatalf("output keeps a next cursor after following every page:\n%s", run.stdout)
				}
			})
		}
	}
}

func TestVolumesShowJSONKeepsBytesAndFullIDs(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), appHealthShowCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	got := decodeJSONObject(t, run.stdout)
	want := decodeJSONObject(t, testVolumeBody)
	if !jsonEqual(got, want) {
		t.Fatalf("json = %v\nwant %v", got, want)
	}
	if len(api.sent(http.MethodGet, testVolumeRefsPath)) != 0 {
		t.Fatal("show --format json read the references it does not print")
	}
}

func jsonEqual(a, b map[string]any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return bytes.Equal(ra, rb)
}

func TestVolumesShowTableAddsTheUses(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testBlockingReferences),
	})

	run := runVolumesTable(t, api, appHealthShowCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stdout, testVolumeDigest, "9.9 GiB")
	requireRow(t, run.stdout, colUsedBy, "img-gen v7 (current app version)")
	requireRow(t, run.stdout, colRollbackFor, "img-gen v3")
}

func TestVolumesShowSurvivesUnimplementedReferences(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   answer(http.StatusNotImplemented, testNotImplemented),
	})

	run := runVolumesTable(t, api, appHealthShowCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stdout, testVolumeDigest, "not implemented by the API yet")
}

func TestVolumesShowMarksTheUsesUnavailableWhenPagingFails(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath: {
			{
				status: http.StatusOK,
				body:   `{"blocking":[{"appId":"img-gen","appVersionNumber":7,"kind":"current-app-version"}],"rollbackTargets":[],"nextCursor":"r1"}`,
			},
			{
				status: http.StatusOK,
				body:   `{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"}],"nextCursor":"r1"}`,
			},
		},
	})

	run := runVolumesTable(t, api, appHealthShowCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireRow(t, run.stdout, colUsedBy, "unavailable", "same page cursor twice")
	requireRow(t, run.stdout, colRollbackFor, "unavailable", "same page cursor twice")
	if strings.Contains(run.stdout, "img-gen") {
		t.Fatalf("show printed some uses of an incomplete read:\n%s", run.stdout)
	}
}

func TestVolumesCreateSendsNameAndDescription(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testVolumesPath: answer(http.StatusCreated, testVolumeBody),
	})

	run := runVolumesTable(t, api, testCreateCommand, testVolume, "--description", "Model weights", testEnvFlag, testEnvironment)

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodPost, testVolumesPath)
	if len(sent) != 1 {
		t.Fatalf("requests = %+v", sent)
	}
	body := decodeJSONObject(t, sent[0].body)
	if body["name"] != testVolume || body["description"] != "Model weights" {
		t.Fatalf("body = %v", body)
	}
	if sent[0].query.Get(testEnvironmentParam) != testEnvironment {
		t.Fatalf("query = %v, want environment=%s", sent[0].query, testEnvironment)
	}
	requireOutput(t, run.stdout, testVolume)
}

func TestVolumesCreateLeavesOutAnUnsetDescription(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testVolumesPath: answer(http.StatusCreated, testSecondVolumeBody),
	})

	run := runVolumesTable(t, api, testCreateCommand, "reference-data")

	if run.err != nil {
		t.Fatal(run.err)
	}
	body := decodeJSONObject(t, api.sent(http.MethodPost, testVolumesPath)[0].body)
	if _, ok := body["description"]; ok {
		t.Fatalf("body = %v, want no description", body)
	}
}

func TestVolumesRefuseANameTheAPIRejects(t *testing.T) {
	api := newVolumeAPI(t, nil)

	run := runVolumesTable(t, api, appHealthShowCommand, "Model_Weights")

	if run.err == nil || !strings.Contains(run.err.Error(), "volume name") {
		t.Fatalf("err = %v, want a name error", run.err)
	}
	if len(api.requests) != 0 {
		t.Fatalf("requests = %+v, want none", api.requests)
	}
}

func TestVolumeNamesFollowTheAPIPattern(t *testing.T) {
	longest := "a" + strings.Repeat("b", 62)
	for name, valid := range map[string]bool{
		longest:       true,
		longest + "c": false,
		"a.b_c-1":     true,
		".weights":    false,
		"-weights":    false,
		"_weights":    false,
		"":            false,
	} {
		err := volumeNameArg(nil, []string{name})
		if (err == nil) != valid {
			t.Errorf("%q: err = %v, want valid %v", name, err, valid)
		}
	}
}

func TestVolumesUpdateSetsOrClearsTheDescription(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "set",
			args: []string{"--description", "fp16"},
			want: `{"description":"fp16"}`,
		},
		{
			name: "clear",
			args: []string{testClearFlag, "description"},
			want: `{"description":null}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newVolumeAPI(t, map[string][]stubResponse{
				"PATCH " + testSharedVolumePath: ok(testVolumeBody),
			})

			run := runVolumesTable(t, api, append([]string{testUpdateCommand, testVolume}, tc.args...)...)

			if run.err != nil {
				t.Fatal(run.err)
			}
			sent := api.sent(http.MethodPatch, testSharedVolumePath)
			if len(sent) != 1 || sent[0].body != tc.want {
				t.Fatalf("requests = %+v, want body %s", sent, tc.want)
			}
		})
	}
}

func TestVolumesUpdateNeedsOneChange(t *testing.T) {
	cases := map[string][]string{
		"nothing": nil,
		"both":    {"--description", "x", testClearFlag, "description"},
		"unknown": {testClearFlag, "name"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			api := newVolumeAPI(t, nil)

			run := runVolumesTable(t, api, append([]string{testUpdateCommand, testVolume}, args...)...)

			if run.err == nil {
				t.Fatal("err = nil")
			}
			if len(api.requests) != 0 {
				t.Fatalf("requests = %+v, want none", api.requests)
			}
		})
	}
}

func TestVolumesDeleteRefusesAVolumeInUse(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testBlockingReferences),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume, testYesFlag)

	requireErr(t, run, "in use", "img-gen v7 (current app version)", "nothing was deleted")
	requireRow(t, run.stdout, "current app version", effectBlocks)
	requireRow(t, run.stdout, "rollback target", effectLosesRollback)
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("a Volume in use was deleted")
	}
}

func TestVolumesDeleteConfirmsTheRollbackLoss(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"GET " + testVolumeRefsPath:      ok(testRollbackReferences),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	run := runVolumes(t, api, "", terminalInput{strings.NewReader("y\n")}, testDeleteCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stderr, "removes the rollback of img-gen v3", "Delete Volume model-weights in production?")
	requireRow(t, run.stdout, colLostRollback, "img-gen v3")
	sent := api.sent(http.MethodDelete, testSharedVolumePath)
	if len(sent) != 1 || sent[0].query.Get(testConfirmParam) != "true" {
		t.Fatalf("requests = %+v, want one confirmed delete", sent)
	}
	if reads := len(api.sent(http.MethodGet, testVolumeRefsPath)); reads != 2 {
		t.Fatalf("references read %d times, want before and after the prompt", reads)
	}
}

func TestVolumesDeleteAsksAgainWhenTheRollbackTargetsChange(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"GET " + testVolumeRefsPath:      append(ok(testRollbackReferences), ok(testTwoRollbackReferences)...),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	// One byte per read, as a terminal hands over one line per answer.
	stdin := terminalInput{iotest.OneByteReader(strings.NewReader("y\ny\n"))}
	run := runVolumes(t, api, "", stdin, testDeleteCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stderr, "changed while the prompt waited", "removes the rollback of img-gen v3, img-gen v4")
	if prompts := strings.Count(run.stderr, "Delete Volume model-weights"); prompts != 2 {
		t.Fatalf("prompts = %d, want 2:\n%s", prompts, run.stderr)
	}
	requireRow(t, run.stdout, colLostRollback, "img-gen v3, img-gen v4")
	if reads := len(api.sent(http.MethodGet, testVolumeRefsPath)); reads != 3 {
		t.Fatalf("references read %d times, want 3", reads)
	}
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 1 {
		t.Fatal("want one delete after the second confirmation")
	}
}

func TestVolumesDeleteRefusesAUseThatAppearedDuringThePrompt(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   append(ok(testRollbackReferences), ok(testBlockingReferences)...),
	})

	run := runVolumes(t, api, "", terminalInput{strings.NewReader("y\n")}, testDeleteCommand, testVolume)

	requireErr(t, run, "in use", "img-gen v7 (current app version)", "nothing was deleted")
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("a Volume that came into use during the prompt was deleted")
	}
}

func TestVolumesDeleteYesSkipsThePrompt(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"GET " + testVolumeRefsPath:      ok(testRollbackReferences),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testDeleteCommand, testVolume, "-y")

	if run.err != nil {
		t.Fatal(run.err)
	}
	got := decodeJSONObject(t, run.stdout)
	lost, _ := got["lostRollback"].([]any)
	if got["name"] != testVolume || got["id"] != testVolumeID || len(lost) != 1 {
		t.Fatalf("json = %v, want the version that lost its rollback", got)
	}
	if reads := len(api.sent(http.MethodGet, testVolumeRefsPath)); reads != 1 {
		t.Fatalf("references read %d times, want once without a prompt", reads)
	}
	if sent := api.sent(http.MethodDelete, testSharedVolumePath); len(sent) != 1 || sent[0].query.Get(testConfirmParam) != "true" {
		t.Fatalf("requests = %+v, want one delete that confirms the rollback loss", sent)
	}
}

func TestVolumesDeleteDeclinedDeletesNothing(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testRollbackReferences),
	})

	run := runVolumes(t, api, "", terminalInput{strings.NewReader("n\n")}, testDeleteCommand, testVolume)

	if !errors.Is(run.err, errDeleteCancelled) {
		t.Fatalf("err = %v, want %v", run.err, errDeleteCancelled)
	}
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("a declined delete was sent")
	}
}

func TestVolumesDeleteWithoutATerminalNeedsYes(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testRollbackReferences),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume)

	if !errors.Is(run.err, errDeleteNeedsConfirm) {
		t.Fatalf("err = %v, want %v", run.err, errDeleteNeedsConfirm)
	}
	requireOutput(t, run.stderr, "removes the rollback of img-gen v3")
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("an unconfirmed delete was sent")
	}
}

func TestVolumesDeleteWithoutATerminalStillPrintsTheUses(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testBlockingReferences),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume)

	requireErr(t, run, "in use", "nothing was deleted")
	requireRow(t, run.stdout, "current app version", effectBlocks)
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("a Volume in use was deleted")
	}
}

func TestVolumesDeleteUnusedSendsNoConfirmation(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"GET " + testVolumeRefsPath:      ok(testNoReferences),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume, testYesFlag)

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodDelete, testSharedVolumePath)
	if len(sent) != 1 || sent[0].query.Has(testConfirmParam) {
		t.Fatalf("requests = %+v, want one unconfirmed delete", sent)
	}
	if got := sent[0].query.Get(testVolumeIDParam); got != testVolumeID {
		t.Fatalf("volumeId = %q, want the id the Volume read returned, %s", got, testVolumeID)
	}
	requireOutput(t, run.stdout, deletedLogically)
}

func TestVolumesDeleteNeverReportsARefusalAsDeleted(t *testing.T) {
	cases := []struct {
		name   string
		refs   []stubResponse
		delete []stubResponse
		want   []string
	}{
		{
			name:   "delete not implemented",
			refs:   ok(testNoReferences),
			delete: answer(http.StatusNotImplemented, testNotImplemented),
			want:   []string{"501 Not Implemented", "Volume model-weights was not deleted", "this API release deletes only", "never had files published", "no app version uses", "retry once it supports"},
		},
		{
			name:   "confirmed rollback loss not implemented",
			refs:   ok(testRollbackReferences),
			delete: answer(http.StatusNotImplemented, testNotImplemented),
			want:   []string{"501 Not Implemented", "Volume model-weights was not deleted", "this API release deletes only", "never had files published"},
		},
		{
			name: "references not implemented",
			refs: answer(http.StatusNotImplemented, testNotImplemented),
			want: []string{"not available yet", "nothing was deleted"},
		},
		{
			name:   "an older version started using it after the references were read",
			refs:   ok(testNoReferences),
			delete: answer(http.StatusConflict, testRollbackConfirmationRequired),
			want:   []string{"older app version started using", "nothing was deleted"},
		},
		{
			name:   "in use after the references were read",
			refs:   ok(testNoReferences),
			delete: answer(http.StatusConflict, testVolumeInUse),
			want:   []string{"came into use", "nothing was deleted", "volumes references model-weights"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string][]stubResponse{
				"GET " + testSharedVolumePath: ok(testVolumeBody),
				"GET " + testVolumeRefsPath:   tc.refs,
			}
			if tc.delete != nil {
				responses["DELETE "+testSharedVolumePath] = tc.delete
			}
			api := newVolumeAPI(t, responses)

			run := runVolumesTable(t, api, testDeleteCommand, testVolume, testYesFlag)

			requireErr(t, run, tc.want...)
			if run.stdout != "" {
				t.Fatalf("stdout = %q, want nothing reported as deleted", run.stdout)
			}
		})
	}
}

func TestVolumesReferencesListsEachUse(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath:   ok(testBlockingReferences),
	})

	run := runVolumesTable(t, api, testReferencesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireRow(t, run.stdout, "current app version", effectBlocks)
	requireRow(t, run.stdout, "rollback target", effectLosesRollback)
}

func TestVolumesFilesFollowsEveryPageOfOneFileList(t *testing.T) {
	page := func(digest, path, next string) stubResponse {
		return stubResponse{
			status: http.StatusOK,
			body:   `{"manifestSha256":"` + digest + `","data":[{"path":"` + path + `","mode":365,"size":2048,"sha256":"` + testOtherDigest + `"}],"nextCursor":` + next + `}`,
		}
	}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: {
			page(testVolumeDigest, "a.bin", `"c1"`),
			// an upload completed: the listing starts again
			page(testOtherDigest, "b.bin", `null`),
			page(testOtherDigest, "a.bin", `"c1"`),
			page(testOtherDigest, "c.bin", `null`),
		},
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testFilesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	got := decodeJSONObject(t, run.stdout)
	data, _ := got["data"].([]any)
	if got["manifestSha256"] != testOtherDigest || len(data) != 2 {
		t.Fatalf("json = %v, want the two files of the newer list", got)
	}
	if sent := api.sent(http.MethodGet, testVolumeFilesPath); sent[0].query.Get("limit") != "1000" {
		t.Fatalf("limit = %v, want 1000", sent[0].query)
	}
}

func TestVolumesFilesGivesUpWhenTheFilesKeepChanging(t *testing.T) {
	var responses []stubResponse
	for i := range testVolumeFileListAttempts {
		digest := testVolumeDigest
		if i%2 == 1 {
			digest = testOtherDigest
		}
		responses = append(responses,
			stubResponse{
				status: http.StatusOK,
				body:   `{"manifestSha256":"` + digest + `","data":[],"nextCursor":"c1"}`,
			},
			stubResponse{
				status: http.StatusOK,
				body:   `{"manifestSha256":"changed","data":[],"nextCursor":null}`,
			},
		)
	}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: responses,
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	if run.err == nil || !strings.Contains(run.err.Error(), "kept changing") {
		t.Fatalf("err = %v, want the files kept changing", run.err)
	}
}

func TestVolumesFilesKeepsTheRetryAdviceAfterStaleCursors(t *testing.T) {
	var responses []stubResponse
	for range testVolumeFileListAttempts {
		responses = append(responses,
			stubResponse{
				status: http.StatusOK,
				body:   `{"manifestSha256":"` + testVolumeDigest + `","data":[],"nextCursor":"c1"}`,
			},
			stubResponse{
				status: http.StatusBadRequest,
				body:   `{"type":"https://docs.runware.ai/serverless/errors#bad-request","title":"Bad Request","status":400,"detail":"stale cursor"}`,
			},
		)
	}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: responses,
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	requireErr(t, run, "kept changing", "retry once uploads to it finish", "stale cursor")
	var text bytes.Buffer
	cmdutil.PrintErrorTo(log.New(&text), io.Discard, output.FormatTable, run.err)
	requireOutput(t, text.String(), "kept changing", "retry once uploads to it finish", "stale cursor")
	re, ok := errors.AsType[*transport.RunwareError](run.err)
	if !ok || re.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v, want the API's 400 kept for structured output", run.err)
	}
}

func TestVolumesDeleteHelpSaysWhatBlocksADelete(t *testing.T) {
	long := oneLine(newVolumesDeleteCmd(log.New(io.Discard)).Long)
	requireOutput(t, long, "is not deleted", "asks first", "lose their rollback")
	for _, stale := range []string{"older API release", "501"} {
		if strings.Contains(long, stale) {
			t.Fatalf("help still describes an older API release:\n%s", long)
		}
	}
	if strings.Contains(long, "For now") {
		t.Fatalf("help still says the API never deletes a published Volume:\n%s", long)
	}
	if strings.Contains(long, "can be deleted") {
		t.Fatalf("help still says a Volume older versions use can be deleted:\n%s", long)
	}
}

func TestVolumesFilesSaysAnEmptyVolumeHasNoFiles(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: ok(`{"data":[],"nextCursor":null}`),
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stderr, "has no files yet")
}

func TestVolumesFilesSaysAnEmptiedVolumeMountsAsAnEmptyFolder(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: ok(`{"manifestSha256":"` + testVolumeDigest + `","data":[],"nextCursor":null}`),
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stderr, "were all removed", "empty folder")
	if strings.Contains(run.stderr, "no files yet") {
		t.Errorf("stderr = %q, says an emptied Volume never had files", run.stderr)
	}
}

func TestVolumesFilesTableShowsHumanSizesAndModes(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: ok(`{"manifestSha256":"` + testVolumeDigest + `","data":[{"path":"unet/model.safetensors","mode":292,"size":10270000000,"sha256":"` + testOtherDigest + `"}]}`),
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stdout, "unet/model.safetensors", "9.6 GiB", "0444", "0e1d2c3b")
}

func TestVolumesSettingsShowsAccessAndLimits(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsEnabled),
	})

	run := runVolumesTable(t, api, "settings")

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireRow(t, run.stdout, "Available", "yes")
	requireRow(t, run.stdout, colMaxStored, "1.0 TiB")
	requireRow(t, run.stdout, colMaxFileSize, "250.0 GiB")
	requireRow(t, run.stdout, colMaxFiles, "100000")
	requireRow(t, run.stdout, colMaxMounted, "500.0 GiB")
	requireRow(t, run.stdout, colUploadDeadline, "24h0m0s")
	refuteRow(t, run.stdout, colStored)
}

func TestVolumesSettingsFailsAfterPrintingWhenNotEnabled(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsDisabled),
	})

	run := runVolumesTable(t, api, "settings")

	if !errors.Is(run.err, errVolumesNotEnabled) {
		t.Fatalf("err = %v, want %v", run.err, errVolumesNotEnabled)
	}
	requireRefusalWording(t, run.err.Error())
	// The literal pins the label users see; colAvailable alone would follow
	// a change back to the old one.
	requireRow(t, run.stdout, "Available", "no")
	requireRow(t, run.stdout, colMaxMounted, "250.0 GiB")
}

func TestVolumesSettingsJSONLeavesUsageToUsage(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsEnabled),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), "settings")

	if run.err != nil {
		t.Fatal(run.err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, run.stdout)
	}
	if _, ok := got["usage"]; ok {
		t.Fatalf("settings prints the usage, which 'volumes usage' shows:\n%s", run.stdout)
	}
	var settings serverlessapi.VolumeSettings
	if err := json.Unmarshal([]byte(run.stdout), &settings); err != nil {
		t.Fatalf("decode: %v\n%s", err, run.stdout)
	}
	if !settings.Available || settings.Limits.MaxStoredBytes != 1099511627776 {
		t.Fatalf("settings lacks the access or the limits:\n%s", run.stdout)
	}
}

func TestVolumesSettingsTakesNoEnvironment(t *testing.T) {
	withDefaultEnvironment(t, testEnvironment)
	cmd := newVolumesSettingsCmd(log.New(io.Discard))
	if cmd.Flags().Lookup(environmentFlag) != nil {
		t.Fatal("settings takes --env, but settings belong to the organization")
	}
}

func TestVolumesUsageShowsStoredBytesAgainstTheLimit(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsEnabled),
	})

	run := runVolumesTable(t, api, testUsageCommand)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireRow(t, run.stdout, colStored, "12.0 GiB")
	requireRow(t, run.stdout, colMaxStored, "1.0 TiB")
	requireRow(t, run.stdout, colFree, "1012.0 GiB")
	requireOutput(t, run.stderr, volumeUsageNote)
	if strings.Contains(run.stdout, colAvailable) {
		t.Fatalf("usage shows access, which belongs to settings:\n%s", run.stdout)
	}
}

func TestVolumesUsageFailsAfterPrintingWhenNotEnabled(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsDisabledWithUsage),
	})

	run := runVolumesTable(t, api, testUsageCommand)

	if !errors.Is(run.err, errVolumesNotEnabled) {
		t.Fatalf("err = %v, want %v", run.err, errVolumesNotEnabled)
	}
	requireRow(t, run.stdout, colStored, "0 B")
	requireRow(t, run.stdout, colMaxStored, "1.0 TiB")

	run = runVolumes(t, api, testFormatJSON, strings.NewReader(""), testUsageCommand)

	if !errors.Is(run.err, errVolumesNotEnabled) {
		t.Fatalf("JSON err = %v, want %v", run.err, errVolumesNotEnabled)
	}
	var got volumeUsageResult
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("JSON output did not print the usage before failing: %v\n%s", err, run.stdout)
	}
}

func TestVolumesUsageYAMLKeepsBytes(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsEnabled),
	})

	run := runVolumes(t, api, testFormatYAML, strings.NewReader(""), testUsageCommand)

	if run.err != nil {
		t.Fatal(run.err)
	}
	var got map[string]int64
	if err := yaml.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, run.stdout)
	}
	want := map[string]int64{
		"storedBytes":    12884901888,
		"maxStoredBytes": 1099511627776,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("usage = %v, want %v", got, want)
	}
	if strings.Contains(run.stderr, volumeUsageNote) {
		t.Fatalf("YAML output printed the table note on stderr:\n%s", run.stderr)
	}
}

// volumeFreeCase is one usage for TestVolumesUsageTableShowsTheHeadroom.
type volumeFreeCase struct {
	name  string
	usage volumeUsageResult
	// stored, maxStored and free are the three table values.
	stored, maxStored, free string
}

// Near the limit the rounded Stored and Max stored can look equal, so the Free
// row has to show the headroom; past the limit it shows none.
func TestVolumesUsageTableShowsTheHeadroom(t *testing.T) {
	for _, tc := range []volumeFreeCase{
		{
			name: "40 MiB left of 500 GiB",
			usage: volumeUsageResult{
				StoredBytes:    500<<30 - 40<<20,
				MaxStoredBytes: 500 << 30,
			},
			stored:    "500.0 GiB",
			maxStored: "500.0 GiB",
			free:      "40.0 MiB",
		},
		{
			name: "past the limit",
			usage: volumeUsageResult{
				StoredBytes:    2 << 40,
				MaxStoredBytes: 1 << 40,
			},
			stored:    "2.0 TiB",
			maxStored: "1.0 TiB",
			free:      "0 B",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := [][]any{
				{colStored, tc.stored},
				{colMaxStored, tc.maxStored},
				{colFree, tc.free},
			}
			if got := tc.usage.Rows(); !reflect.DeepEqual(got, want) {
				t.Fatalf("rows = %v, want %v", got, want)
			}
		})
	}
}

func TestVolumesUsageJSONKeepsBytes(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeSettings: ok(testSettingsEnabled),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testUsageCommand)

	if run.err != nil {
		t.Fatal(run.err)
	}
	var got volumeUsageResult
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, run.stdout)
	}
	want := volumeUsageResult{
		StoredBytes:    12884901888,
		MaxStoredBytes: 1099511627776,
	}
	if got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	if strings.Contains(run.stderr, volumeUsageNote) {
		t.Fatalf("JSON output printed the table note on stderr:\n%s", run.stderr)
	}
}

// The settings and usage help say Shared Volumes are available to an
// organization, not enabled for it: every active organization has them.
func TestVolumesAccessHelpSaysAvailable(t *testing.T) {
	for _, cmd := range []*cobra.Command{
		newVolumesSettingsCmd(log.New(io.Discard)),
		newVolumesUsageCmd(log.New(io.Discard)),
	} {
		long := oneLine(cmd.Long)
		if !strings.Contains(long, "available to") {
			t.Errorf("%s help lacks %q:\n%s", cmd.Use, "available to", long)
		}
		if strings.Contains(long, "enabled for") {
			t.Errorf("%s help holds %q:\n%s", cmd.Use, "enabled for", long)
		}
	}
}

// The usage help must hold the note the table prints, so the two cannot drift.
func TestVolumesUsageHelpHoldsTheNote(t *testing.T) {
	cmd := newVolumesUsageCmd(log.New(io.Discard))
	if !strings.Contains(cmd.Long, volumeUsageNote) {
		t.Fatalf("usage help lacks volumeUsageNote:\n%s", cmd.Long)
	}
}

func TestVolumesUsageTakesNoEnvironment(t *testing.T) {
	withDefaultEnvironment(t, testEnvironment)
	cmd := newVolumesUsageCmd(log.New(io.Discard))
	if cmd.Flags().Lookup(environmentFlag) != nil {
		t.Fatal("usage takes --env, but usage belongs to the organization")
	}
}

// volumeEnvironmentCommands are the Volume commands that address one
// environment, with the requests they send.
func volumeEnvironmentCommands() map[string][]string {
	return map[string][]string{
		appHealthListCommand:                   {appHealthListCommand},
		testCreateCommand:                      {testCreateCommand, testVolume},
		appHealthShowCommand:                   {appHealthShowCommand, testVolume},
		testUpdateCommand:                      {testUpdateCommand, testVolume, "--description", "x"},
		testUpdateCommand + " " + testNameFlag: {testUpdateCommand, testVolume, testNameFlag, testNewVolume},
		testDeleteCommand:                      {testDeleteCommand, testVolume, testYesFlag},
		testReferencesCommand:                  {testReferencesCommand, testVolume},
		testFilesCommand:                       {testFilesCommand, testVolume},
	}
}

func volumeHappyAPI(t *testing.T) *volumeAPI {
	return newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumesPath:         ok(`{"data":[]}`),
		"POST " + testVolumesPath:        answer(http.StatusCreated, testVolumeBody),
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"PATCH " + testSharedVolumePath:  ok(testVolumeBody),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
		"GET " + testVolumeRefsPath:      ok(testNoReferences),
		"GET " + testVolumeFilesPath:     ok(`{"data":[]}`),
	})
}

func TestVolumesSendTheEnvironmentEveryCommandAddresses(t *testing.T) {
	for name, args := range volumeEnvironmentCommands() {
		t.Run(name+"/flag", func(t *testing.T) {
			api := volumeHappyAPI(t)

			run := runVolumesTable(t, api, append(args, testEnvFlag, testEnvironment)...)

			if run.err != nil {
				t.Fatal(run.err)
			}
			requireEveryRequestIn(t, api, testEnvironment)
		})
		t.Run(name+"/production by default", func(t *testing.T) {
			api := volumeHappyAPI(t)

			run := runVolumesTable(t, api, args...)

			if run.err != nil {
				t.Fatal(run.err)
			}
			requireEveryRequestIn(t, api, "")
		})
	}
}

func requireEveryRequestIn(t *testing.T, api *volumeAPI, environment string) {
	t.Helper()
	if len(api.requests) == 0 {
		t.Fatal("no request sent")
	}
	for _, r := range api.requests {
		got := ""
		if v := r.query[testEnvironmentParam]; len(v) > 0 {
			got = v[0]
		}
		if got != environment {
			t.Errorf("%s %s environment = %q, want %q", r.method, r.path, got, environment)
		}
	}
}

func TestVolumesUseTheDefaultEnvironment(t *testing.T) {
	api := volumeHappyAPI(t)
	srv := httptest.NewServer(api)
	defer srv.Close()
	withDefaultEnvironment(t, testEnvironment)
	t.Setenv("RUNWARE_API_KEY", "test-key")
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", srv.URL)
	cmd := NewCmd(log.New(io.Discard))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{testVolumesGroup, appHealthListCommand})
	_ = captureServerlessCommandOutput(t, cmd)

	requireEveryRequestIn(t, api, testEnvironment)
}

func decodeVolume(t *testing.T, body string) serverlessapi.Volume {
	t.Helper()
	var v serverlessapi.Volume
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestVolumesErrorsSayWhatToDoNext(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		responses map[string][]stubResponse
		want      []string
		// refusal is a case whose error is the refusal for an organization
		// without Shared Volumes.
		refusal bool
	}{
		{
			name: "Volumes unavailable",
			args: []string{appHealthListCommand},
			responses: map[string][]stubResponse{
				"GET " + testVolumesPath:    answer(http.StatusNotFound, testNoRoute),
				"GET " + testVolumeSettings: ok(testSettingsDisabled),
			},
			want:    testRefusalWants,
			refusal: true,
		},
		{
			name: "Volumes unavailable on create",
			args: []string{testCreateCommand, testVolume},
			responses: map[string][]stubResponse{
				"POST " + testVolumesPath:   answer(http.StatusNotFound, testNoRoute),
				"GET " + testVolumeSettings: ok(testSettingsDisabled),
			},
			want:    []string{testNotEnabled, "nothing was created"},
			refusal: true,
		},
		{
			name: "not found",
			args: []string{appHealthShowCommand, testVolume, testEnvFlag, testEnvironment},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:                         answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testVolumeSettings:                           ok(testSettingsEnabled),
				"GET " + testEnvironmentsPath + "/" + testEnvironment: ok(testEnvironmentBody),
			},
			want: []string{"no Volume named model-weights in environment staging", "volumes list --env staging"},
		},
		{
			name: "unknown environment",
			args: []string{appHealthShowCommand, testVolume, testEnvFlag, testEnvironment},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:                         answer(http.StatusNotFound, testEnvironmentNotFound),
				"GET " + testVolumeSettings:                           ok(testSettingsEnabled),
				"GET " + testEnvironmentsPath + "/" + testEnvironment: answer(http.StatusNotFound, testEnvironmentNotFound),
			},
			want: []string{"environment not found"},
		},
		{
			name: "create refused with 404 while enabled",
			args: []string{testCreateCommand, testVolume},
			responses: map[string][]stubResponse{
				"POST " + testVolumesPath:   answer(http.StatusNotFound, testNoRoute),
				"GET " + testVolumeSettings: ok(testSettingsEnabled),
			},
			want: []string{"no route matches the request path"},
		},
		{
			name: "settings unreadable on a 404",
			args: []string{appHealthShowCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testVolumeSettings:   answer(http.StatusInternalServerError, `{"title":"Internal Server Error","status":500}`),
			},
			want: []string{"volume not found"},
		},
		{
			name: "Volumes unavailable with settings unreadable",
			args: []string{appHealthShowCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusNotFound, testNoRoute),
				"GET " + testVolumeSettings:   answer(http.StatusInternalServerError, `{"title":"Internal Server Error","status":500}`),
			},
			want: []string{"no route matches the request path"},
		},
		{
			name: "not implemented",
			args: []string{testFilesCommand, testVolume},
			responses: map[string][]stubResponse{
				"GET " + testVolumeFilesPath: answer(http.StatusNotImplemented, testNotImplemented),
			},
			want: []string{"Listing a Volume's files is not available yet", "501", testRetryAfterRelease},
		},
		{
			name: "name taken",
			args: []string{testCreateCommand, testVolume},
			responses: map[string][]stubResponse{
				"POST " + testVolumesPath: answer(http.StatusConflict, testNameTaken),
			},
			want: []string{"already exists in environment production", "choose another name"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newVolumeAPI(t, tc.responses)

			run := runVolumesTable(t, api, tc.args...)

			requireErr(t, run, tc.want...)
			if tc.refusal && run.err != nil {
				requireRefusalWording(t, run.err.Error())
			}
			if run.stdout != "" {
				t.Fatalf("stdout = %q, want nothing printed on a refusal", run.stdout)
			}
		})
	}
}

func TestVolumesYAMLUsesTheAPIFieldNames(t *testing.T) {
	var buf bytes.Buffer
	if err := output.PrintTo(&buf, output.FormatYAML, volumeResult{
		volume: decodeVolume(t, testVolumeBody),
	}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, key := range []string{"logicalBytes:", "fileCount:", "manifestSha256:", "createdAt:"} {
		if !strings.Contains(out, key) {
			t.Errorf("yaml lacks %q:\n%s", key, out)
		}
	}
	if slices.Contains(strings.Fields(out), "logicalbytes:") {
		t.Errorf("yaml lowercased a field name:\n%s", out)
	}
}

func TestVolumesReferencesFollowEveryPage(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeRefsPath: {
			{
				status: http.StatusOK,
				body:   `{"blocking":[{"appId":"img-gen","appVersionNumber":7,"kind":"current-app-version"}],"rollbackTargets":[],"nextCursor":"r1"}`,
			},
			{
				status: http.StatusOK,
				body:   `{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"}]}`,
			},
		},
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testReferencesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	got := decodeJSONObject(t, run.stdout)
	blocking, _ := got["blocking"].([]any)
	rollback, _ := got["rollbackTargets"].([]any)
	if len(blocking) != 1 || len(rollback) != 1 {
		t.Fatalf("json = %v, want the uses of both pages", got)
	}
	sent := api.sent(http.MethodGet, testVolumeRefsPath)
	if len(sent) != 2 || sent[0].query.Get("limit") != "100" || sent[1].query.Get("cursor") != "r1" {
		t.Fatalf("requests = %+v, want two pages of 100", sent)
	}
}

func TestVolumesDeleteRefusesABlockingUseOnALaterPage(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath: {
			{
				status: http.StatusOK,
				body:   `{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"kind":"rollback-target"}],"nextCursor":"r1"}`,
			},
			{
				status: http.StatusOK,
				body:   `{"blocking":[{"appId":"img-gen","appVersionNumber":7,"kind":"running-worker"}],"rollbackTargets":[]}`,
			},
		},
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume, testYesFlag)

	requireErr(t, run, "in use", "img-gen v7 (running worker)", "nothing was deleted")
	if len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatal("a Volume in use was deleted")
	}
}

func TestVolumesDeleteOfAnUnknownVolumeReadsNothingElse(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
		"GET " + testVolumeSettings:   ok(testSettingsEnabled),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume, testYesFlag)

	requireErr(t, run, "no Volume named model-weights in environment production", "nothing was deleted")
	if len(api.sent(http.MethodGet, testVolumeRefsPath)) != 0 || len(api.sent(http.MethodDelete, testSharedVolumePath)) != 0 {
		t.Fatalf("requests = %+v, want only the Volume and settings reads", api.requests)
	}
}

func TestVolumesFilesStartAgainOnAStaleCursor(t *testing.T) {
	page := func(digest, path, next string) stubResponse {
		return stubResponse{
			status: http.StatusOK,
			body:   `{"manifestSha256":"` + digest + `","data":[{"path":"` + path + `","mode":292,"size":1,"sha256":"` + testOtherDigest + `"}],"nextCursor":` + next + `}`,
		}
	}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: {
			page(testVolumeDigest, "a.bin", `"c1"`),
			// an upload completed, so the cursor of the old list is refused
			{
				status: http.StatusBadRequest,
				body:   `{"type":"https://docs.runware.ai/serverless/errors#bad-request","title":"Bad Request","status":400,"detail":"stale cursor"}`,
			},
			page(testOtherDigest, "a.bin", `"c2"`),
			page(testOtherDigest, "b.bin", `null`),
		},
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testFilesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	got := decodeJSONObject(t, run.stdout)
	data, _ := got["data"].([]any)
	if got["manifestSha256"] != testOtherDigest || len(data) != 2 {
		t.Fatalf("json = %v, want the two files of the newer list", got)
	}
	sent := api.sent(http.MethodGet, testVolumeFilesPath)
	if len(sent) != 4 || sent[2].query.Has("cursor") {
		t.Fatalf("requests = %+v, want the listing to start again from the first page", sent)
	}
}

func TestVolumesFilesKeepsAFirstPageBadRequest(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeFilesPath: answer(http.StatusBadRequest, `{"title":"Bad Request","status":400,"detail":"bad limit"}`),
	})

	run := runVolumesTable(t, api, testFilesCommand, testVolume)

	requireErr(t, run, "bad limit")
	if sent := api.sent(http.MethodGet, testVolumeFilesPath); len(sent) != 1 {
		t.Fatalf("requests = %d, want one: a first page's 400 is not a changed list", len(sent))
	}
}

func TestVolumesGroupHoldsPutAndTheManagementCommands(t *testing.T) {
	cmd := newVolumesCmd(log.New(io.Discard))
	var names []string
	for _, sub := range cmd.Commands() {
		names = append(names, sub.Name())
	}
	want := []string{createCommand, testDeleteCommand, testFilesCommand, appHealthListCommand, "put", testReferencesCommand, testRemoveCommand, "settings", appHealthShowCommand, testUpdateCommand, testUsageCommand}
	if !slices.Equal(names, want) {
		t.Fatalf("commands = %v, want %v", names, want)
	}
}

func TestVolumesReferencesMarkADeletedApp(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testVolumeRefsPath: ok(`{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":3,"appDeleted":true,"kind":"rollback-target"}]}`),
	})

	run := runVolumesTable(t, api, testReferencesCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireRow(t, run.stdout, "img-gen (deleted app)", "3", effectLosesRollback)
}

func TestVolumesDeleteForceSkipsThePrompt(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:    ok(testVolumeBody),
		"GET " + testVolumeRefsPath:      ok(testRollbackReferences),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	run := runVolumesTable(t, api, testDeleteCommand, testVolume, "--force")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if sent := api.sent(http.MethodDelete, testSharedVolumePath); len(sent) != 1 || sent[0].query.Get(testConfirmParam) != "true" {
		t.Fatalf("requests = %+v, want one confirmed delete", sent)
	}
}

func TestVolumesDeleteAsksAgainWhenARollbackTargetIsReplaced(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath: ok(testVolumeBody),
		"GET " + testVolumeRefsPath: append(ok(testRollbackReferences),
			ok(`{"blocking":[],"rollbackTargets":[{"appId":"img-gen","appVersionNumber":4,"kind":"rollback-target"}]}`)...),
		"DELETE " + testSharedVolumePath: answer(http.StatusNoContent, ""),
	})

	// One byte per read, as a terminal hands over one line per answer.
	stdin := terminalInput{iotest.OneByteReader(strings.NewReader("y\ny\n"))}
	run := runVolumes(t, api, "", stdin, testDeleteCommand, testVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	requireOutput(t, run.stderr, "changed while the prompt waited", "removes the rollback of img-gen v4")
	if prompts := strings.Count(run.stderr, "Delete Volume model-weights"); prompts != 2 {
		t.Fatalf("prompts = %d, want 2:\n%s", prompts, run.stderr)
	}
	requireRow(t, run.stdout, colLostRollback, "img-gen v4")
}

const (
	testRemoveCommand = "rm"
	testRemovePath    = testSharedVolumePath + "/files/remove"
	testRemovalID     = "3f1c9a52-7d0e-4b8a-9c64-1e2f5a7b8c90"
	testRemovedBody   = `{"removalId":"` + testRemovalID + `","volumeId":"` + testVolumeID + `","changed":true,"manifestSha256":"` + testVolumeDigest + `","missingPaths":["gone.bin"]}`
	testFolderRefused = `{"type":"https://docs.runware.ai/serverless/errors#volume-removal-path-is-folder","title":"Conflict","status":409,"detail":"a path names a folder","errors":[{"detail":"names a folder; pass recursive","pointer":"/paths/1"}]}`
	testRemovalReused = `{"type":"https://docs.runware.ai/serverless/errors#volume-removal-id-reused","title":"Conflict","status":409,"detail":"the removal id was used for a different request"}`
)

// removalBody decodes the body of a removal request the stub received.
func removalBody(t *testing.T, r volumeRequest) (id string, paths []any, recursive any) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(r.body), &body); err != nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	id, _ = body["removalId"].(string)
	paths, _ = body["paths"].([]any)
	return id, paths, body["recursive"]
}

func TestVolumesRmReportsMissingPathsOnStderrAndSucceeds(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: ok(testRemovedBody),
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin", "gone.bin", "--env", testEnvironment)

	if run.err != nil {
		t.Fatalf("err = %v, want success although a path was missing", run.err)
	}
	requireOutput(t, run.stderr, "1 path(s) matched no file", "gone.bin")
	requireRow(t, run.stdout, "Paths matched", "1")
	requireRow(t, run.stdout, "Paths not found", "1")
	requireRow(t, run.stdout, "Volume changed", "yes")
	sent := api.sent(http.MethodPost, testRemovePath)
	if len(sent) != 1 {
		t.Fatalf("removals sent = %d, want 1", len(sent))
	}
	if got := sent[0].query.Get(testEnvironmentParam); got != testEnvironment {
		t.Errorf("environment = %q, want staging", got)
	}
	id, paths, recursive := removalBody(t, sent[0])
	if _, err := uuid.Parse(id); err != nil {
		t.Errorf("removalId = %q, want a UUID", id)
	}
	if !reflect.DeepEqual(paths, []any{"keep.bin", "gone.bin"}) {
		t.Errorf("paths = %v", paths)
	}
	if recursive != nil {
		t.Errorf("recursive = %v, want it omitted without -r", recursive)
	}
}

func TestVolumesRmPrintsTheAnswerAsJSON(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: ok(testRemovedBody),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testRemoveCommand, "--yes", testVolume, "keep.bin")

	if run.err != nil {
		t.Fatal(run.err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("stdout %q: %v", run.stdout, err)
	}
	if got["removalId"] != testRemovalID || got["changed"] != true || !reflect.DeepEqual(got["missingPaths"], []any{"gone.bin"}) {
		t.Errorf("json = %v", got)
	}
}

func TestVolumesRmSendsRecursive(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: ok(`{"removalId":"` + testRemovalID + `","volumeId":"` + testVolumeID + `","changed":true,"missingPaths":[]}`),
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", "-r", testVolume, "checkpoints/")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if strings.Contains(run.stderr, "matched no file") {
		t.Errorf("stderr warns without a missing path:\n%s", run.stderr)
	}
	sent := api.sent(http.MethodPost, testRemovePath)
	if len(sent) != 1 {
		t.Fatalf("removals sent = %d, want 1", len(sent))
	}
	_, paths, recursive := removalBody(t, sent[0])
	if recursive != true {
		t.Errorf("recursive = %v, want true", recursive)
	}
	if !reflect.DeepEqual(paths, []any{"checkpoints"}) {
		t.Errorf("paths = %v, want the trailing slash dropped", paths)
	}
}

// TestVolumesRmWritesPathsAsTheAPITakesThem: the API refuses a leading "./"
// and a trailing slash, which shells add.
func TestVolumesRmWritesPathsAsTheAPITakesThem(t *testing.T) {
	for in, want := range map[string]string{
		"./w.bin":   "w.bin",
		"././dir//": "dir",
		"dir/b.bin": "dir/b.bin",
		".hidden":   ".hidden",
	} {
		got, err := removalPaths([]string{in})
		if err != nil || got[0] != want {
			t.Errorf("removalPaths(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestVolumesRmRefusesAPathTheAPIRefusesBeforeSending(t *testing.T) {
	for in, reason := range map[string]string{
		"./":          "is empty",
		"/":           "is empty",
		"//":          "is empty",
		".":           `has a "." component`,
		"/abs/a.bin/": "is absolute",
		"a/../b":      `has a ".." component`,
		"../w.bin":    `has a ".." component`,
	} {
		t.Run(in, func(t *testing.T) {
			api := newVolumeAPI(t, map[string][]stubResponse{})

			run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin", in)

			requireErr(t, run, fmt.Sprintf("path %q %s", in, reason))
			if len(api.requests) != 0 {
				t.Fatalf("requests = %d, want none", len(api.requests))
			}
		})
	}
}

func TestVolumesRmAsksBeforeRemoving(t *testing.T) {
	cases := map[string]struct {
		stdin    io.Reader
		wantErr  string
		requests int
	}{
		"yes at a terminal":   {stdin: terminalInput{strings.NewReader("y\n")}, requests: 1},
		"no at a terminal":    {stdin: terminalInput{strings.NewReader("n\n")}, wantErr: "remove canceled"},
		"no terminal, no yes": {stdin: strings.NewReader(""), wantErr: "re-run with --yes or --force"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			api := newVolumeAPI(t, map[string][]stubResponse{
				"POST " + testRemovePath: ok(testRemovedBody),
			})

			run := runVolumes(t, api, "", tc.stdin, testRemoveCommand, "-r", testVolume, "unet")

			if tc.wantErr != "" {
				requireErr(t, run, tc.wantErr)
			} else if run.err != nil {
				t.Fatal(run.err)
			}
			if n := len(api.sent(http.MethodPost, testRemovePath)); n != tc.requests {
				t.Fatalf("requests = %d, want %d", n, tc.requests)
			}
			if tc.stdin != nil && name != "no terminal, no yes" {
				requireOutput(t, run.stderr, `Remove "unet", with every file under a folder, from Volume `+testVolume)
			}
		})
	}
}

func TestVolumesRmInterruptedAtThePromptSendsNothing(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: ok(testRemovedBody),
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	run := runVolumesContext(ctx, t, api, "", terminalInput{strings.NewReader("y\n")}, testRemoveCommand, testVolume, "keep.bin")

	if !errors.Is(run.err, context.Canceled) {
		t.Fatalf("err = %v, want the interrupt", run.err)
	}
	if strings.Contains(run.err.Error(), "may have been applied") {
		t.Errorf("err = %q, says a removal that was never sent may have been applied", run.err)
	}
	if n := len(api.requests); n != 0 {
		t.Fatalf("requests = %d, want none", n)
	}
}

func TestVolumesRmInterruptedSaysTheRemovalMayHaveBeenApplied(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)

	err := volumeRemoveError(cmd, nil, fmt.Errorf("remove volume files: %w", context.Canceled), testVolume, []string{"keep.bin"})

	if !errors.Is(err, context.Canceled) || !cmdutil.IsResumable(err) {
		t.Fatalf("err = %v, want an interrupt the CLI still prints", err)
	}
	if _, ok := errors.AsType[*transport.RunwareError](err); ok {
		t.Errorf("err = %v carries an API error, whose message would replace the warning", err)
	}
	for _, want := range []string{"may have been applied", "runware serverless volumes files " + testVolume} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
}

func TestVolumesRmSendsEachPathOnce(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: ok(testRemovedBody),
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "dir", "./a.bin", "dir/", "a.bin")

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodPost, testRemovePath)
	if len(sent) != 1 {
		t.Fatalf("requests = %d, want 1", len(sent))
	}
	_, paths, _ := removalBody(t, sent[0])
	if got := fmt.Sprint(paths); got != "[dir a.bin]" {
		t.Errorf("paths = %s, want [dir a.bin]: each path once, in the order given", got)
	}
}

func TestVolumesRmRefusesMoreThanTheAPITakes(t *testing.T) {
	api := newVolumeAPI(t, nil)
	args := []string{testRemoveCommand, testVolume}
	for i := range maxRemovalPaths + 1 {
		args = append(args, fmt.Sprintf("f%d.bin", i))
	}
	// A repeated path counts once, as the API counts it.
	args = append(args, "f0.bin")

	run := runVolumesTable(t, api, args...)

	requireErr(t, run, "1001 paths given", "at most 1000")
	if len(api.requests) != 0 {
		t.Fatalf("requests = %d, want none", len(api.requests))
	}
}

func TestVolumesRmAfterARetryDoesNotClaimNothingWasRemoved(t *testing.T) {
	gone := stubResponse{status: http.StatusBadGateway, body: `{"type":"about:blank","title":"Bad Gateway","status":502}`}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: {gone, {status: http.StatusNotImplemented, body: `{"type":"about:blank","title":"Not Implemented","status":501}`}},
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin")

	requireErr(t, run, "may have been applied")
	if strings.Contains(run.err.Error(), "nothing was removed") {
		t.Errorf("err = %v, claims nothing was removed after a retry", run.err)
	}
	if n := len(api.sent(http.MethodPost, testRemovePath)); n != 2 {
		t.Fatalf("requests = %d, want 2: a 502 is retried", n)
	}
}

func TestVolumesRmWarnsAfterRetriesRunOut(t *testing.T) {
	gone := stubResponse{status: http.StatusBadGateway, body: `{"type":"about:blank","title":"Bad Gateway","status":502}`}
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: {gone, gone, gone},
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin")

	requireErr(t, run, "may have been applied", "check with 'runware serverless volumes files "+testVolume)
	re, ok := errors.AsType[*transport.RunwareError](run.err)
	if !ok || !strings.Contains(re.Message, "may have been applied") {
		t.Errorf("err = %#v, want an API error whose message warns, for structured output", run.err)
	}
	if n := len(api.sent(http.MethodPost, testRemovePath)); n != 3 {
		t.Fatalf("requests = %d, want 3", n)
	}
}

func TestVolumesRmExplainsAFolderRefusal(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: answer(http.StatusConflict, testFolderRefused),
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin", "checkpoints")

	requireErr(t, run, `"checkpoints" is a folder`, "nothing was removed", "-r")
}

func TestVolumesRmExplainsAReusedRemovalID(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: answer(http.StatusConflict, testRemovalReused),
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin")

	requireErr(t, run, "removal id", "nothing was removed", "run the command again")
}

func TestVolumesRmRetriesWithTheSameRemovalID(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"POST " + testRemovePath: {
			{status: http.StatusServiceUnavailable, body: `{"type":"https://docs.runware.ai/serverless/errors#unavailable","title":"Service Unavailable","status":503}`},
			{status: http.StatusOK, body: testRemovedBody},
		},
	})

	run := runVolumesTable(t, api, testRemoveCommand, "--yes", testVolume, "keep.bin", "gone.bin")

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodPost, testRemovePath)
	if len(sent) != 2 {
		t.Fatalf("requests = %d, want 2", len(sent))
	}
	first, _, _ := removalBody(t, sent[0])
	second, _, _ := removalBody(t, sent[1])
	if first == "" || first != second {
		t.Errorf("removal ids = %q and %q, want the same one", first, second)
	}
}

func TestVolumesRmNeedsAVolumeAndAPath(t *testing.T) {
	api := newVolumeAPI(t, nil)

	run := runVolumesTable(t, api, testRemoveCommand, testVolume)

	if run.err == nil {
		t.Fatal("err = nil, want an arguments error")
	}
	if len(api.requests) != 0 {
		t.Fatalf("requests = %+v, want none", api.requests)
	}
}
