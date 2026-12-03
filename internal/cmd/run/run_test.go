package run

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/schema"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// test-local string constants to satisfy the goconst linter.
const (
	testFieldMessages = "messages"
	testFieldRole     = "role"
	testFieldContent  = "content"
	testMsg0Role      = "messages.0.role"
	testMsg0Content   = "messages.0.content"
	testMsg1Role      = "messages.1.role"
	testMsg1Content   = "messages.1.content"
	test3DURL1        = "https://cdn.runware.ai/3d/a.glb"
	test3DURL2        = "https://cdn.runware.ai/3d/b.glb"
	testUUIDKey       = "uuid"
)

// ---- collectCompletions array-index tests ----

func TestCollectCompletions_StaysAtIndex0WhenPartiallyFilled(t *testing.T) {
	// Bug scenario: messages.0.role is set but messages.0.content is not.
	// The completer must still suggest messages.0.content=, not messages.1.*.
	itemNode := schema.Node{
		Type: schema.TypeObject,
		Properties: map[string]schema.Node{
			testFieldRole:    {Type: schema.TypeString},
			testFieldContent: {Type: schema.TypeString},
		},
	}
	node := schema.Node{
		Properties: map[string]schema.Node{
			testFieldMessages: {
				Type:  schema.TypeArray,
				Items: &itemNode,
			},
		},
	}
	provided := map[string]struct{}{
		testMsg0Role: {},
	}
	nextIdx := func(prefix string) int {
		if prefix == testFieldMessages {
			return 1
		}
		return 0
	}

	completions := collectCompletions("", node, provided, "", nextIdx)
	keys := completionKeys(completions)

	for _, k := range keys {
		if strings.HasPrefix(k, "messages.1.") {
			t.Errorf("should not suggest index 1 while index 0 is incomplete; got %q", k)
		}
	}
	found := false
	for _, k := range keys {
		if k == testMsg0Content {
			found = true
		}
	}
	if !found {
		t.Errorf("expected messages.0.content= in completions; got %v", keys)
	}
}

func TestCollectCompletions_AdvancesToIndex1WhenIndex0Complete(t *testing.T) {
	// Once messages.0.role AND messages.0.content are both set, suggest index 1.
	itemNode := schema.Node{
		Type: schema.TypeObject,
		Properties: map[string]schema.Node{
			testFieldRole:    {Type: schema.TypeString},
			testFieldContent: {Type: schema.TypeString},
		},
	}
	node := schema.Node{
		Properties: map[string]schema.Node{
			testFieldMessages: {
				Type:  schema.TypeArray,
				Items: &itemNode,
			},
		},
	}
	provided := map[string]struct{}{
		testMsg0Role:    {},
		testMsg0Content: {},
	}
	nextIdx := func(prefix string) int {
		if prefix == testFieldMessages {
			return 1
		}
		return 0
	}

	completions := collectCompletions("", node, provided, "", nextIdx)
	keys := completionKeys(completions)

	for _, k := range keys {
		if strings.HasPrefix(k, "messages.0.") {
			t.Errorf("index 0 is complete; should not suggest %q", k)
		}
	}
	found := false
	for _, k := range keys {
		if k == testMsg1Role || k == testMsg1Content {
			found = true
		}
	}
	if !found {
		t.Errorf("expected messages.1.* completions; got %v", keys)
	}
}

// ---- buildRunResult tests ----

func TestBuildRunResult_PriorityFields(t *testing.T) {
	parsed := map[string]any{
		fieldTaskType: "imageInference",
		fieldTaskUUID: "abc-123",
		fieldImageURL: "https://example.com/img.png",
		"seed":        float64(42),
	}
	res := buildRunResult(parsed)

	// imageURL should appear before taskUUID; taskType should be suppressed.
	if len(res.fields) == 0 {
		t.Fatal("expected fields")
	}
	firstKey := res.fields[0].key
	if firstKey != fieldImageURL {
		t.Errorf("first field should be imageURL, got %q", firstKey)
	}
	for _, f := range res.fields {
		if f.key == fieldTaskType {
			t.Error("taskType should be suppressed in table output")
		}
	}

	var hasImageURL bool
	for _, f := range res.fields {
		if f.key == fieldImageURL {
			hasImageURL = true
			if f.value != "https://example.com/img.png" {
				t.Errorf("imageURL value: want URL, got %q", f.value)
			}
		}
	}
	if !hasImageURL {
		t.Error("imageURL should be present in output")
	}
}

// ---- buildRunResult — 3D inference ----

func TestBuildRunResult_3DOutputFiles(t *testing.T) {
	parsed := map[string]any{
		fieldTaskType: taskType3D,
		fieldTaskUUID: "uuid-3d",
		fieldOutputs: map[string]any{
			fieldOutputFiles: []any{
				map[string]any{fieldOutputURL: "https://cdn.runware.ai/3d/model.glb", testUUIDKey: "file-uuid-1"},
			},
		},
		"seed": float64(99),
	}
	res := buildRunResult(parsed)

	// The raw "outputs" blob must not appear — it should be expanded into a "file" row.
	for _, f := range res.fields {
		if f.key == fieldOutputs {
			t.Error("outputs should be suppressed; individual file rows expected instead")
		}
	}

	var fileRow *runResultField
	for i := range res.fields {
		if res.fields[i].key == "file" {
			fileRow = &res.fields[i]
		}
	}
	if fileRow == nil {
		t.Fatal("expected a 'file' row in table output")
	}
	if fileRow.value != "https://cdn.runware.ai/3d/model.glb" {
		t.Errorf("file row value: want URL, got %q", fileRow.value)
	}
}

func TestBuildRunResult_3DOutputFiles_Multi(t *testing.T) {
	parsed := map[string]any{
		fieldTaskType: taskType3D,
		fieldTaskUUID: "uuid-3d-multi",
		fieldOutputs: map[string]any{
			fieldOutputFiles: []any{
				map[string]any{fieldOutputURL: test3DURL1},
				map[string]any{fieldOutputURL: test3DURL2},
			},
		},
	}
	res := buildRunResult(parsed)

	keys := make(map[string]string)
	for _, f := range res.fields {
		keys[f.key] = f.value
	}

	if v, ok := keys["file.1"]; !ok || v != test3DURL1 {
		t.Errorf("file.1: want first URL, got %q (ok=%v)", v, ok)
	}
	if v, ok := keys["file.2"]; !ok || v != test3DURL2 {
		t.Errorf("file.2: want second URL, got %q (ok=%v)", v, ok)
	}
	if _, present := keys[fieldOutputs]; present {
		t.Error("raw outputs blob should be suppressed")
	}
}

// ---- extractOutputFileURLs ----

func TestExtractOutputFileURLs_Valid(t *testing.T) {
	parsed := map[string]any{
		fieldOutputs: map[string]any{
			fieldOutputFiles: []any{
				map[string]any{fieldOutputURL: test3DURL1, testUUIDKey: "u1"},
				map[string]any{fieldOutputURL: test3DURL2, testUUIDKey: "u2"},
			},
		},
	}
	urls := extractOutputFileURLs(parsed)
	if len(urls) != 2 {
		t.Fatalf("want 2 URLs, got %d", len(urls))
	}
	if urls[0] != test3DURL1 {
		t.Errorf("urls[0]: got %q", urls[0])
	}
	if urls[1] != test3DURL2 {
		t.Errorf("urls[1]: got %q", urls[1])
	}
}

func TestExtractOutputFileURLs_Absent(t *testing.T) {
	parsed := map[string]any{fieldImageURL: "https://example.com/img.png"}
	if urls := extractOutputFileURLs(parsed); len(urls) != 0 {
		t.Errorf("want nil/empty, got %v", urls)
	}
}

func TestExtractOutputFileURLs_MissingURL(t *testing.T) {
	// File entries without a "url" field should be skipped gracefully.
	parsed := map[string]any{
		fieldOutputs: map[string]any{
			fieldOutputFiles: []any{
				map[string]any{testUUIDKey: "u1"}, // no url
			},
		},
	}
	if urls := extractOutputFileURLs(parsed); len(urls) != 0 {
		t.Errorf("want empty, got %v", urls)
	}
}

// ---- buildDestPath tests ----

func TestBuildDestPath_SingleResult(t *testing.T) {
	p := buildDestPath("./outputs", "imageURL", "https://cdn.runware.ai/img/foo.png", 0, false)
	if p != "outputs/foo.png" {
		t.Errorf("want outputs/foo.png, got %q", p)
	}
}

func TestBuildDestPath_MultiResult(t *testing.T) {
	// Multi-result: URL filename is preserved as-is (CDN URLs are unique per result).
	p := buildDestPath("./outputs", "imageURL", "https://cdn.runware.ai/img/foo.webp", 1, true)
	if p != "outputs/foo.webp" {
		t.Errorf("want outputs/foo.webp, got %q", p)
	}
}

func TestBuildDestPath_URLWithQueryString(t *testing.T) {
	p := buildDestPath("./outputs", "videoURL", "https://cdn.runware.ai/v/bar.mp4?token=xyz", 0, false)
	if p != "outputs/bar.mp4" {
		t.Errorf("want outputs/bar.mp4, got %q", p)
	}
}

func TestBuildDestPath_NoExtension(t *testing.T) {
	// URL with no extension: filename is still preserved from URL path.
	p := buildDestPath("./outputs", "imageURL", "https://cdn.runware.ai/img/foo", 0, false)
	if p != "outputs/foo" {
		t.Errorf("want outputs/foo, got %q", p)
	}
}

func TestBuildDestPath_FallbackNoPath(t *testing.T) {
	// URL with no path segment falls back to generic stem.
	p := buildDestPath("./outputs", "imageURL", "https://cdn.runware.ai/", 0, false)
	if p != "outputs/image" {
		t.Errorf("want outputs/image, got %q", p)
	}
}

func TestBuildDestPath_FallbackMulti(t *testing.T) {
	// Fallback path still appends index for multi-result.
	p := buildDestPath("./outputs", "videoURL", "https://cdn.runware.ai/", 1, true)
	if p != "outputs/video-2" {
		t.Errorf("want outputs/video-2, got %q", p)
	}
}

// ---- preset merge helpers ----

// mergePresetParams replicates the merge logic from run.go for unit testing:
// preset params are defaults; CLI key=value args override them. Returns the
// merged set as a map[string]string, or an error for malformed args.
func mustMerge(t *testing.T, presetParams map[string]string, kvArgs []string) map[string]string {
	t.Helper()
	m, err := mergePresetParams(presetParams, kvArgs)
	if err != nil {
		t.Fatalf("mergePresetParams: unexpected error: %v", err)
	}
	return m
}

func TestPresetMerge_PresetOnly(t *testing.T) {
	params := map[string]string{
		"width":          "512",
		"height":         "768",
		"positivePrompt": "A portrait",
	}
	got := mustMerge(t, params, nil)
	if got["width"] != "512" {
		t.Errorf("width: want 512, got %q", got["width"])
	}
	if got["positivePrompt"] != "A portrait" {
		t.Errorf("positivePrompt: want %q, got %q", "A portrait", got["positivePrompt"])
	}
}

func TestPresetMerge_CLIOverridesPreset(t *testing.T) {
	params := map[string]string{
		"width":  "512",
		"height": "768",
	}
	kvArgs := []string{"width=1024"}
	got := mustMerge(t, params, kvArgs)
	// CLI arg should win
	if got["width"] != "1024" {
		t.Errorf("width: want 1024 (CLI overrides preset), got %q", got["width"])
	}
	// Preset param not in CLI remains
	if got["height"] != "768" {
		t.Errorf("height: want 768 (from preset), got %q", got["height"])
	}
}

func TestPresetMerge_CLIOnly(t *testing.T) {
	got := mustMerge(t, nil, []string{"positivePrompt=Sunset", "width=1024"})
	if got["positivePrompt"] != "Sunset" {
		t.Errorf("positivePrompt: want Sunset, got %q", got["positivePrompt"])
	}
	if got["width"] != "1024" {
		t.Errorf("width: want 1024, got %q", got["width"])
	}
}

func TestPresetMerge_AdditionalCLIParams(t *testing.T) {
	params := map[string]string{"width": "512"}
	kvArgs := []string{"positivePrompt=Sunset over mountains"}
	got := mustMerge(t, params, kvArgs)
	if got["width"] != "512" {
		t.Errorf("width: want 512, got %q", got["width"])
	}
	if got["positivePrompt"] != "Sunset over mountains" {
		t.Errorf("positivePrompt: want %q, got %q", "Sunset over mountains", got["positivePrompt"])
	}
}

func TestPresetMerge_EmptyPresetAndCLI(t *testing.T) {
	got := mustMerge(t, nil, nil)
	if len(got) != 0 {
		t.Errorf("expected empty map, got %v", got)
	}
}

func TestPresetMerge_InvalidArgNoEquals(t *testing.T) {
	// An arg without '=' must error, matching the non-preset path via schema.ParseKV.
	_, err := mergePresetParams(nil, []string{"badarg"})
	if err == nil {
		t.Fatal("expected error for arg without '=', got nil")
	}
	if !strings.Contains(err.Error(), "must be in key=value form") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestPresetMerge_InvalidArgEmptyKey(t *testing.T) {
	// An arg like "=value" has an empty key — must error, matching schema.ParseKV.
	_, err := mergePresetParams(nil, []string{"=value"})
	if err == nil {
		t.Fatal("expected error for arg with empty key, got nil")
	}
	if !strings.Contains(err.Error(), "key must not be empty") {
		t.Errorf("unexpected error message: %v", err)
	}
}

// ---- flag default tests ----

func TestNewCmd_DeliveryMethodDefaultsToAsync(t *testing.T) {
	cmd := NewCmd(log.New(io.Discard))
	got, err := cmd.Flags().GetString("delivery-method")
	if err != nil {
		t.Fatalf("GetString(delivery-method): %v", err)
	}
	if got != string(api.DeliveryMethodAsync) {
		t.Errorf("delivery-method default = %q, want %q", got, api.DeliveryMethodAsync)
	}
}

// ---- helpers ----

// completionKeys extracts the bare key (no "=" suffix, no description) from a
// slice of cobra completions. cobra.CompletionWithDesc formats entries as
// "key=\tdescription", so we strip the tab+description and trailing "=".
func completionKeys(completions []cobra.Completion) []string {
	keys := make([]string, 0, len(completions))
	for _, c := range completions {
		s := c
		if idx := strings.IndexByte(s, '\t'); idx != -1 {
			s = s[:idx]
		}
		s = strings.TrimSuffix(s, "=")
		keys = append(keys, s)
	}
	return keys
}

// captureStdout returns what fn writes to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	fn()
	w.Close() //nolint:errcheck,gosec
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	return string(out)
}

// runUnderRoot is a run command under a root whose --format is format.
func runUnderRoot(format string) *cobra.Command {
	root := &cobra.Command{
		Use: "runware",
	}
	root.PersistentFlags().String("format", format, "")
	cmd := &cobra.Command{
		Use: "run",
	}
	root.AddCommand(cmd)
	return cmd
}

// TestPrintSubmitted_PrintsTheAcknowledgmentAndTheResultCommand: --no-wait
// prints the acknowledgment on stdout, its taskUUID and taskType in every
// format, and on the log the command that collects the result.
func TestPrintSubmitted_PrintsTheAcknowledgmentAndTheResultCommand(t *testing.T) {
	const taskUUID = "7fbf4fc9-5b61-461c-84a4-1e496da4debb"
	ack, err := json.Marshal(map[string]any{
		"taskType": "videoInference",
		"taskUUID": taskUUID,
		"cost":     0.01,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, format := range []string{"table", "json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			cmd := runUnderRoot(format)
			var logged bytes.Buffer

			var printErr error
			out := captureStdout(t, func() {
				printErr = printSubmitted(cmd, log.New(&logged), api.Submission{
					TaskUUID:      uuid.MustParse(taskUUID),
					TaskType:      "videoInference",
					NumberResults: 1,
				}, []json.RawMessage{ack})
			})

			if printErr != nil {
				t.Fatalf("printSubmitted: %v", printErr)
			}
			if !strings.Contains(out, taskUUID) || !strings.Contains(out, "videoInference") {
				t.Errorf("stdout does not carry the taskUUID and taskType:\n%s", out)
			}
			if format == "json" {
				var printed map[string]any
				if err := json.Unmarshal([]byte(out), &printed); err != nil {
					t.Errorf("stdout is not the JSON acknowledgment: %v\n%s", err, out)
				}
				if printed["cost"] != 0.01 {
					t.Errorf("cost = %#v, want the number the API sent", printed["cost"])
				}
			}
			if format == "yaml" {
				var printed map[string]any
				if err := yaml.Unmarshal([]byte(out), &printed); err != nil {
					t.Errorf("stdout is not the YAML acknowledgment: %v\n%s", err, out)
				}
				if printed["cost"] != 0.01 {
					t.Errorf("cost = %#v, want the number the API sent", printed["cost"])
				}
			}
			if !strings.Contains(logged.String(), "runware result "+taskUUID) {
				t.Errorf("log does not say how to collect the result: %q", logged.String())
			}
		})
	}
}

// TestPrintSubmitted_UnreadableAcknowledgment: an acknowledgment that is not
// an object still prints the taskUUID that was sent, since the API took the
// task, and the log keeps what it said.
func TestPrintSubmitted_UnreadableAcknowledgment(t *testing.T) {
	cmd := runUnderRoot("json")
	sub := submittedForTest()
	var logged bytes.Buffer

	var printErr error
	out := captureStdout(t, func() {
		printErr = printSubmitted(cmd, log.New(&logged), sub, []json.RawMessage{json.RawMessage(`"accepted"`)})
	})

	if printErr != nil {
		t.Fatalf("printSubmitted: %v", printErr)
	}
	var printed map[string]any
	if err := json.Unmarshal([]byte(out), &printed); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if printed[fieldTaskUUID] != sub.TaskUUID.String() {
		t.Errorf("stdout = %v, want the taskUUID that was sent", printed)
	}
	if !strings.Contains(logged.String(), "accepted") || !strings.Contains(logged.String(), "runware result "+sub.TaskUUID.String()) {
		t.Errorf("log %q does not keep the acknowledgment and the collect command", logged.String())
	}
}

// submittedForTest is a task sent with numberResults=4.
func submittedForTest() api.Submission {
	return api.Submission{
		TaskUUID:      uuid.MustParse("0b3a1f3e-6d1c-4f7a-9a51-6c0f1f5e8d21"),
		TaskType:      taskTypeVideo,
		NumberResults: 4,
	}
}

// TestPrintSubmitted_NoAcknowledgmentPrintsWhatWasSent: an empty reply still
// prints the taskUUID that was sent, since the task runs either way.
func TestPrintSubmitted_NoAcknowledgmentPrintsWhatWasSent(t *testing.T) {
	cmd := runUnderRoot("json")
	sub := submittedForTest()

	var printErr error
	out := captureStdout(t, func() {
		printErr = printSubmitted(cmd, log.New(io.Discard), sub, nil)
	})

	if printErr != nil {
		t.Fatalf("printSubmitted: %v", printErr)
	}
	var printed map[string]any
	if err := json.Unmarshal([]byte(out), &printed); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if printed[fieldTaskUUID] != sub.TaskUUID.String() || printed[fieldTaskType] != sub.TaskType {
		t.Errorf("stdout = %v, want the taskUUID and taskType that were sent", printed)
	}
}

// TestPrintSubmitted_CollectsWithTheSentTaskAndEveryResult: whatever taskUUID
// the acknowledgment carries, none or another one, stdout names the one that
// was sent, and so does the command that collects the result, which also waits
// for every result the task asked for.
func TestPrintSubmitted_CollectsWithTheSentTaskAndEveryResult(t *testing.T) {
	sub := submittedForTest()
	for name, ack := range map[string]map[string]any{
		"no taskUUID": {
			fieldTaskType: taskTypeVideo,
		},
		"another taskUUID": {
			fieldTaskType: taskTypeVideo,
			fieldTaskUUID: "7fbf4fc9-5b61-461c-84a4-1e496da4debb",
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(ack)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var logged bytes.Buffer

			out := captureStdout(t, func() {
				if err := printSubmitted(runUnderRoot("json"), log.New(&logged), sub, []json.RawMessage{raw}); err != nil {
					t.Errorf("printSubmitted: %v", err)
				}
			})

			var printed map[string]any
			if err := json.Unmarshal([]byte(out), &printed); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, out)
			}
			if printed[fieldTaskUUID] != sub.TaskUUID.String() {
				t.Errorf("stdout = %v, want the taskUUID that was sent", printed)
			}
			want := "runware result " + sub.TaskUUID.String() + " --number-results 4"
			if !strings.Contains(logged.String(), want) {
				t.Errorf("log %q does not carry %q", logged.String(), want)
			}
		})
	}
}

// countingPollServer answers each getResponse poll with one more success item
// than the last, so a poll that waits for n results sends n polls.
type countingPollServer struct {
	mu    sync.Mutex
	polls int
}

func (s *countingPollServer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.polls++
	n := s.polls
	s.mu.Unlock()
	items := make([]map[string]any, 0, n)
	for range n {
		items = append(items, map[string]any{
			fieldTaskType: taskTypeVideo,
			fieldTaskUUID: submittedForTest().TaskUUID.String(),
			fieldStatus:   "success",
		})
	}
	w.Header().Set("Content-Type", "application/json")
	reply := map[string]any{
		"data": items,
	}
	json.NewEncoder(w).Encode(reply) //nolint:errcheck,gosec
}

// resultPollsCase runs runware result with flags and the polls it should send.
type resultPollsCase struct {
	name  string
	flags []string
	polls int
}

// TestResultCmd_WaitsForTheNumberOfResults: --number-results makes runware
// result poll until that many results are ready, as runware run does, and
// without it one result is enough.
func TestResultCmd_WaitsForTheNumberOfResults(t *testing.T) {
	for _, tc := range []resultPollsCase{
		{
			name:  "one by default",
			polls: 1,
		},
		{
			name:  "the number asked for",
			flags: []string{"--number-results", "3"},
			polls: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &countingPollServer{}
			srv := httptest.NewServer(server)
			defer srv.Close()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("RUNWARE_API_KEY", "key")
			t.Setenv("RUNWARE_BASE_URL", srv.URL)
			root := runUnderRoot("json").Root()
			root.PersistentFlags().String("transport", "http", "")
			root.AddCommand(NewResultCmd(log.New(io.Discard)))
			args := append([]string{"result", submittedForTest().TaskUUID.String(), "--no-download", "--poll-interval", "1ms"}, tc.flags...)
			root.SetArgs(args)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			var execErr error
			captureStdout(t, func() {
				execErr = root.ExecuteContext(ctx)
			})

			if execErr != nil {
				t.Fatalf("result: %v", execErr)
			}
			server.mu.Lock()
			defer server.mu.Unlock()
			if server.polls != tc.polls {
				t.Errorf("result stopped after %d polls, want %d", server.polls, tc.polls)
			}
		})
	}
}

// resultCommandCase is a task's number of results and its collect command.
type resultCommandCase struct {
	numberResults int
	want          string
}

// TestResultCommand_NamesTheNumberOfResultsAboveOne: the collect command asks
// for the task's results only when it has more than one, which is the default.
func TestResultCommand_NamesTheNumberOfResultsAboveOne(t *testing.T) {
	sub := submittedForTest()
	for _, tc := range []resultCommandCase{
		{
			numberResults: 1,
			want:          "runware result " + sub.TaskUUID.String(),
		},
		{
			numberResults: 2,
			want:          "runware result " + sub.TaskUUID.String() + " --number-results 2",
		},
	} {
		sub.NumberResults = tc.numberResults
		if got := resultCommand(sub); got != tc.want {
			t.Errorf("numberResults %d: got %q, want %q", tc.numberResults, got, tc.want)
		}
	}
}

// TestAckResult_TaskFirstThenEveryFieldOnce: the table puts taskUUID and
// taskType first, then each other field once, in key order.
func TestAckResult_TaskFirstThenEveryFieldOnce(t *testing.T) {
	res := ackResult(map[string]any{
		"cost":        0.01,
		fieldTaskType: taskTypeVideo,
		fieldStatus:   "queued",
		fieldTaskUUID: submittedForTest().TaskUUID.String(),
	})

	keys := make([]string, 0, len(res.fields))
	for _, field := range res.fields {
		keys = append(keys, field.key)
	}
	want := []string{fieldTaskUUID, fieldTaskType, "cost", "status"}
	if !slices.Equal(keys, want) {
		t.Errorf("rows %v, want %v", keys, want)
	}
}

// fakeRunner stands in for api.Client: its Run records the options, hands
// OnSubmit submitted and returns replies.
type fakeRunner struct {
	submitted api.Submission
	replies   []json.RawMessage
	opts      api.RunOptions
}

func (f *fakeRunner) Run(_ context.Context, _ string, _ []string, opts api.RunOptions) ([]json.RawMessage, error) {
	f.opts = opts
	if opts.OnSubmit != nil {
		opts.OnSubmit(f.submitted)
	}
	return f.replies, nil
}

// TestRunTask_NoWaitPrintsTheSentTaskAndHowToCollectIt: --no-wait reaches Run,
// and the command prints the taskUUID that was sent and the command that
// collects every result, not the hint for a run that goes on waiting.
func TestRunTask_NoWaitPrintsTheSentTaskAndHowToCollectIt(t *testing.T) {
	ack, err := json.Marshal(map[string]any{
		fieldTaskType: taskTypeVideo,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	runner := &fakeRunner{
		submitted: submittedForTest(),
		replies:   []json.RawMessage{ack},
	}
	var logged bytes.Buffer
	flags := runFlags{
		noWait:     true,
		noDownload: true,
	}

	var runErr error
	out := captureStdout(t, func() {
		runErr = runTask(runUnderRoot("json"), log.New(&logged), runner, cmdutil.NewSpinner(""), "model", nil, flags)
	})

	if runErr != nil {
		t.Fatalf("runTask: %v", runErr)
	}
	if !runner.opts.NoWait {
		t.Error("Run was not asked for NoWait")
	}
	var printed map[string]any
	if err := json.Unmarshal([]byte(out), &printed); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	sent := runner.submitted.TaskUUID.String()
	if printed[fieldTaskUUID] != sent {
		t.Errorf("stdout = %v, want the taskUUID that was sent", printed)
	}
	if !strings.Contains(logged.String(), "Collect the result with: runware result "+sent+" --number-results 4") {
		t.Errorf("log %q does not say how to collect every result", logged.String())
	}
	if strings.Contains(logged.String(), "To resume waiting") {
		t.Errorf("log %q has the hint of a run that waits", logged.String())
	}
}

// TestRunTask_ResumeHintCollectsEveryResult: a run that waits prints how to
// resume it, asking for every result the task asked for.
func TestRunTask_ResumeHintCollectsEveryResult(t *testing.T) {
	result, err := json.Marshal(map[string]any{
		fieldTaskType: taskTypeVideo,
		fieldStatus:   "success",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	runner := &fakeRunner{
		submitted: submittedForTest(),
		replies:   []json.RawMessage{result},
	}
	var logged bytes.Buffer
	flags := runFlags{
		noDownload: true,
	}

	var runErr error
	captureStdout(t, func() {
		runErr = runTask(runUnderRoot("json"), log.New(&logged), runner, cmdutil.NewSpinner(""), "model", nil, flags)
	})

	if runErr != nil {
		t.Fatalf("runTask: %v", runErr)
	}
	want := "To resume waiting if interrupted: runware result " + runner.submitted.TaskUUID.String() + " --number-results 4"
	if !strings.Contains(logged.String(), want) {
		t.Errorf("log %q does not carry %q", logged.String(), want)
	}
}
