package serverless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/config"
	"github.com/runware/runware-cli/internal/output"
	"github.com/runware/runware-cli/internal/volumes/put"
	"gopkg.in/yaml.v3"
)

const (
	testVolume  = "model-weights"
	testVolume2 = "model-weights-copy"
	// testMissingVolume is a Volume the fake API does not hold.
	testMissingVolume = "no-such-volume"
	testNotFound      = "not found"
	// testNotEnabled is in the line for an organization without Shared Volumes
	// and in the line that keeps that cause open, so an avoid excludes both.
	testNotEnabled = "not available to"
)

// The refusal for an organization without Shared Volumes points at the
// settings and at support. It does not ask for beta access, and it does not
// say "yet", which would tell a disabled organization to wait.
var (
	testRefusalWants = []string{testNotEnabled, "still being set up", "volumes settings", "Runware support"}
	testRefusalAvoid = []string{"beta access", "enabled", "yet"}
)

// requireRefusalWording fails unless msg is worded as the refusal for an
// organization without Shared Volumes.
func requireRefusalWording(t *testing.T, msg string) {
	t.Helper()
	for _, want := range testRefusalWants {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q lacks %q", msg, want)
		}
	}
	for _, avoid := range testRefusalAvoid {
		if strings.Contains(msg, avoid) {
			t.Errorf("refusal %q holds %q", msg, avoid)
		}
	}
}

var testTree = map[string]string{
	"config.json":       `{"layers": 4}`,
	"unet/weights.bin":  strings.Repeat("w", 70000),
	"vae/decoder.bin":   strings.Repeat("d", 1200),
	"tokenizer/vocab.t": "a b c",
}

func mustPut(t *testing.T, r putRun) put.Summary {
	t.Helper()
	if r.err != nil {
		t.Fatalf("put: %v\nstderr: %s", r.err, r.stderr)
	}
	var s put.Summary
	if err := json.Unmarshal([]byte(r.stdout), &s); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, r.stdout)
	}
	return s
}

func actions(s put.Summary) map[string]string {
	out := make(map[string]string, len(s.Files))
	for _, f := range s.Files {
		out[f.Path] = f.Action
	}
	return out
}

func requireOneLine(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("put succeeded, want an error naming %q", wants)
	}
	msg := err.Error()
	if strings.Contains(msg, "\n") {
		t.Errorf("error is more than one line: %q", msg)
	}
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", msg, want)
		}
	}
}

func hasCall(calls []string, prefix, contains string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) && strings.Contains(c, contains) {
			return true
		}
	}
	return false
}

func TestVolumesPutIsRegisteredInTheVolumesGroup(t *testing.T) {
	root := NewCmd(log.New(io.Discard))
	put, _, err := root.Find([]string{segVolumes, putUse})
	if err != nil || put.Name() != "put" {
		t.Fatalf("volumes put is not registered: %v", err)
	}
	if put.Parent().Hidden {
		t.Error("the volumes group is hidden")
	}
	for _, flag := range []string{toFlag, concurrencyFlag, environmentFlag} {
		if put.Flags().Lookup(flag) == nil {
			t.Errorf("volumes put has no --%s", flag)
		}
	}
	if put.Flags().ShorthandLookup(environmentShorthand) == nil {
		t.Errorf("volumes put has no -%s", environmentShorthand)
	}
}

func TestVolumesPutConcurrencyDefaultsToTheEngineDefault(t *testing.T) {
	root := NewCmd(log.New(io.Discard))
	cmd, _, err := root.Find([]string{segVolumes, putUse})
	if err != nil {
		t.Fatal(err)
	}
	flag := cmd.Flags().Lookup(concurrencyFlag)
	if flag == nil {
		t.Fatalf("volumes put has no --%s", concurrencyFlag)
	}
	if want := strconv.Itoa(put.DefaultParallelism); flag.DefValue != want {
		t.Errorf("--%s defaults to %s, want %s", concurrencyFlag, flag.DefValue, want)
	}
	if err := cmd.Flags().Set(concurrencyFlag, "not-a-number"); err == nil {
		t.Errorf("--%s accepted a value that is not a number", concurrencyFlag)
	}
}

func TestValidatePutConcurrency(t *testing.T) {
	for _, n := range []int{1, 2, put.DefaultParallelism, put.MaxParallelism} {
		if err := validatePutConcurrency(n); err != nil {
			t.Errorf("--%s %d: %v", concurrencyFlag, n, err)
		}
	}
	want := fmt.Sprintf("--%s must be between 1 and %d", concurrencyFlag, put.MaxParallelism)
	for _, n := range []int{-1, 0, put.MaxParallelism + 1, 1000} {
		err := validatePutConcurrency(n)
		if err == nil || err.Error() != want {
			t.Errorf("--%s %d: error %v, want %q", concurrencyFlag, n, err, want)
		}
	}
}

func TestVolumesPutRefusesConcurrencyOutOfRangeBeforeAnyRequest(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	dir := newTree(t, testTree)
	for _, value := range []string{"0", strconv.Itoa(put.MaxParallelism + 1)} {
		r := f.run(formatJSON, false, testVolume, dir, "--"+concurrencyFlag, value)
		requireOneLine(t, r.err, "--"+concurrencyFlag, "between 1 and")
	}
	if calls := f.callLog(); len(calls) != 0 {
		t.Errorf("a refused --%s made requests: %v", concurrencyFlag, calls)
	}
}

// overlapTransport counts the parts in flight. The first part waits until a second one starts, or
// until wait passes, so a put that may send two parts at once does.
type overlapTransport struct {
	inner    put.Transport
	wait     time.Duration
	mu       sync.Mutex
	inFlight int
	most     int
	calls    int
	second   chan struct{}
	closed   bool // second is closed; in flight can reach 2 again after dropping to 1
}

func (o *overlapTransport) PutPart(ctx context.Context, target put.Target, body io.Reader, length int64) (put.Secret, error) {
	o.mu.Lock()
	o.calls++
	first := o.calls == 1
	o.inFlight++
	o.most = max(o.most, o.inFlight)
	if o.inFlight > 1 && !o.closed {
		close(o.second)
		o.closed = true
	}
	o.mu.Unlock()
	if first {
		select {
		case <-o.second:
		case <-time.After(o.wait):
		}
	}
	defer func() {
		o.mu.Lock()
		o.inFlight--
		o.mu.Unlock()
	}()
	return o.inner.PutPart(ctx, target, body, length)
}

// concurrencyCase is a --concurrency value, whether two parts may be in flight at once, and how long
// the first part waits for a second. Where a second must start, the wait only bounds a failing run, so
// it is long enough for a slow runner. Where none may start, every run spends the whole wait, so it is
// short: long enough for a second part to start when the flag does not reach the engine.
type concurrencyCase struct {
	concurrency string
	overlap     bool
	wait        time.Duration
}

// TestVolumesPutConcurrencyBoundsThePartsInFlight: --concurrency reaches the upload engine, so with 1
// no second part starts while the first is in flight, and with more than 1 a second one does.
func TestVolumesPutConcurrencyBoundsThePartsInFlight(t *testing.T) {
	for _, tc := range []concurrencyCase{
		{
			concurrency: "1",
			overlap:     false,
			wait:        100 * time.Millisecond,
		},
		{
			concurrency: "4",
			overlap:     true,
			wait:        5 * time.Second,
		},
	} {
		t.Run(tc.concurrency, func(t *testing.T) {
			f := newPutFake(t)
			f.newVolume("", testVolume)
			dir := newTree(t, testTree)
			gate := &overlapTransport{
				wait:   tc.wait,
				second: make(chan struct{}),
			}
			inner := newPartTransport
			newPartTransport = func(baseURL string, logger *slog.Logger) put.Transport {
				gate.inner = inner(baseURL, logger)
				return gate
			}

			got := mustPut(t, f.run(formatJSON, false, testVolume, dir, "--"+concurrencyFlag, tc.concurrency))

			if got.Added != len(testTree) || gate.calls != len(testTree) {
				t.Fatalf("summary = %+v after %d part uploads, want %d files", got, gate.calls, len(testTree))
			}
			if overlap := gate.most > 1; overlap != tc.overlap {
				t.Errorf("with --%s %s, at most %d parts were in flight", concurrencyFlag, tc.concurrency, gate.most)
			}
		})
	}
}

func TestVolumesPutHelpDescribesAdditiveUploads(t *testing.T) {
	root := NewCmd(log.New(io.Discard))
	cmd, _, err := root.Find([]string{segVolumes, putUse})
	if err != nil {
		t.Fatal(err)
	}
	help := strings.ToLower(oneLine(cmd.Long))
	for _, want := range []string{"additive", "run the same command again to resume", "organization id", `"organization: <id>"`, "~/.runware/config.yaml", strings.ToLower(config.OrganizationFromEnvVar)} {
		if !strings.Contains(help, want) {
			t.Errorf("help does not say %q", want)
		}
	}
	for _, promise := range []string{"delete files", "download", "version history"} {
		if strings.Contains(help, promise) {
			t.Errorf("help promises %q", promise)
		}
	}
	if cmd.Example == "" {
		t.Error("help has no example")
	}
}

func TestVolumesPutUploadsADirectoryAndARepeatChangesNothing(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	dir := newTree(t, testTree)

	first := mustPut(t, f.run(formatJSON, false, testVolume, dir))
	files, digest := f.volume("", testVolume)
	if got, want := slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(testTree)); !slices.Equal(got, want) {
		t.Fatalf("Volume files = %v, want %v", got, want)
	}
	if !first.Changed || first.Added != len(testTree) || first.ManifestSHA256 != digest || first.BytesSent == 0 {
		t.Fatalf("first summary = %+v, digest %s", first, digest)
	}

	again := mustPut(t, f.run(formatJSON, false, testVolume, dir))
	_, after := f.volume("", testVolume)
	if after != digest || again.ManifestSHA256 != digest {
		t.Fatalf("digest moved from %s to %s (summary %s)", digest, after, again.ManifestSHA256)
	}
	if again.Changed || again.BytesSent != 0 || again.Reused != len(testTree) || again.Added+again.Replaced != 0 {
		t.Fatalf("repeat summary = %+v, want no change and 0 bytes", again)
	}
}

func TestVolumesPutReportsAddedReplacedAndReused(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.newVolume("", testVolume2)
	dir := newTree(t, testTree)
	mustPut(t, f.run(formatJSON, false, testVolume, dir))

	writeTree(t, dir, map[string]string{"extra/notes.txt": "new"})
	added := mustPut(t, f.run(formatJSON, false, testVolume, dir))
	if added.Added != 1 || actions(added)["extra/notes.txt"] != put.ActionAdded || added.Replaced != 0 {
		t.Fatalf("adding one file = %+v", added)
	}
	files, _ := f.volume("", testVolume)
	if len(files) != len(testTree)+1 {
		t.Fatalf("Volume lists %d files, want %d", len(files), len(testTree)+1)
	}

	writeTree(t, dir, map[string]string{"config.json": `{"layers": 8}`})
	replaced := mustPut(t, f.run(formatJSON, false, testVolume, dir))
	if replaced.Replaced != 1 || actions(replaced)["config.json"] != put.ActionReplaced || replaced.Added != 0 {
		t.Fatalf("changing one file = %+v", replaced)
	}

	reused := mustPut(t, f.run(formatJSON, false, testVolume2, dir))
	// Every path is new to the second Volume, and all of its content is reused.
	if reused.Added != len(testTree)+1 || reused.Reused != len(testTree)+1 || reused.BytesSent != 0 || reused.Replaced != 0 {
		t.Fatalf("second Volume = %+v, want every file added with reused content and 0 bytes", reused)
	}
}

func TestVolumesPutPlacesFilesUnderTo(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	dir := newTree(t, map[string]string{
		"a.txt":   "a",
		"sub/b.t": "b",
	})
	mustPut(t, f.run(formatJSON, false, testVolume, dir, "--to", "models/base"))
	files, _ := f.volume("", testVolume)
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, []string{"models/base/a.txt", "models/base/sub/b.t"}) {
		t.Fatalf("with --to, files = %v", got)
	}

	f.newVolume("", testVolume2)
	mustPut(t, f.run(formatJSON, false, testVolume2, dir))
	files, _ = f.volume("", testVolume2)
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, []string{"a.txt", "sub/b.t"}) {
		t.Fatalf("without --to, files = %v", got)
	}
}

func TestVolumesPutTargetsTheEnvironment(t *testing.T) {
	cases := []struct {
		name    string
		envVar  string
		args    []string
		wantEnv string
	}{
		{
			name:    "flag",
			args:    []string{"-e", testEnvironment},
			wantEnv: testEnvironment,
		},
		{
			name:    "RUNWARE_ENV",
			envVar:  "dev",
			wantEnv: "dev",
		},
		{
			name:    "flag over RUNWARE_ENV",
			envVar:  "dev",
			args:    []string{"--env", testEnvironment},
			wantEnv: testEnvironment,
		},
		{
			name: testProductionEnvironment,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPutFake(t)
			t.Setenv("RUNWARE_ENV", tc.envVar)
			f.newVolume(tc.wantEnv, testVolume)
			dir := newTree(t, map[string]string{"a.txt": "a"})
			s := mustPut(t, f.run(formatJSON, false, append([]string{testVolume, dir}, tc.args...)...))
			wantName := tc.wantEnv
			if wantName == "" {
				wantName = testProductionEnvironment
			}
			if files, _ := f.volume(tc.wantEnv, testVolume); len(files) != 1 {
				t.Errorf("the Volume in %q holds %d files, want 1", tc.wantEnv, len(files))
			}
			if s.Environment != wantName {
				t.Errorf("summary environment = %q, want %q", s.Environment, wantName)
			}
			for _, call := range f.callLog() {
				if strings.Contains(call, "volumes-key-pair") {
					if strings.Contains(call, "environment=") {
						t.Errorf("the key-pair read names an environment: %s", call)
					}
					continue
				}
				if hasEnv := strings.Contains(call, "?environment="+tc.wantEnv); tc.wantEnv != "" && !hasEnv {
					t.Errorf("call %s does not address %s", call, tc.wantEnv)
				}
				if tc.wantEnv == "" && strings.Contains(call, "environment=") {
					t.Errorf("a production call names an environment: %s", call)
				}
			}
		})
	}
}

func TestVolumesPutSummaryIsTheSameInEveryFormat(t *testing.T) {
	// The same change in each format, each against its own organization, so
	// no run reuses content another one stored.
	dir := newTree(t, testTree)
	formats := map[string]put.Summary{}
	for _, format := range []string{formatJSON, formatYAML, "table"} {
		f := newPutFake(t)
		f.newVolume("", testVolume)
		f.pageSize = 2
		mustPut(t, f.run(formatJSON, false, testVolume, filepath.Join(dir, "unet")))
		r := f.run(format, false, testVolume, dir)
		if r.err != nil {
			t.Fatalf("%s: %v", format, r.err)
		}
		var s put.Summary
		switch format {
		case formatJSON:
			if err := json.Unmarshal([]byte(r.stdout), &s); err != nil {
				t.Fatalf("json stdout is not one object: %v", err)
			}
		case formatYAML:
			var raw map[string]any
			if err := yaml.Unmarshal([]byte(r.stdout), &raw); err != nil {
				t.Fatalf("yaml stdout: %v", err)
			}
			b, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
		default:
			s = parseTextSummary(t, r.stdout)
		}
		files, digest := f.volume("", testVolume)
		if s.ManifestSHA256 == "" || s.ManifestSHA256 != digest {
			t.Errorf("%s digest = %q, Volume reports %s", format, s.ManifestSHA256, digest)
		}
		for _, fr := range s.Files {
			vf, ok := files[fr.Path]
			if !ok || vf.Size != fr.Size || vf.SHA256 != fr.SHA256 {
				t.Errorf("%s reports %+v, Volume lists %+v", format, fr, vf)
			}
		}
		formats[format] = s
	}
	j := formats[formatJSON]
	// Four new paths, one of them with content the first put stored.
	if j.Added != 4 || j.Reused != 1 || j.BytesSent == 0 {
		t.Errorf("json summary = %+v, want 4 added and 1 reused", j)
	}
	for _, format := range []string{formatYAML, "table"} {
		s := formats[format]
		if s.ManifestSHA256 != j.ManifestSHA256 || s.Added != j.Added || s.Replaced != j.Replaced || s.Reused != j.Reused || s.BytesSent != j.BytesSent || !slices.Equal(s.Files, j.Files) {
			t.Errorf("%s summary %+v differs from json %+v", format, s, j)
		}
	}
}

// parseTextSummary reads the text summary back into a Summary.
func parseTextSummary(t *testing.T, text string) put.Summary {
	t.Helper()
	var s put.Summary
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		switch {
		case strings.HasPrefix(strings.TrimSpace(line), "Latest files digest:"):
			s.ManifestSHA256 = fields[len(fields)-1]
		case strings.HasPrefix(strings.TrimSpace(line), "Files:"):
			mustScan(t, line, "  Files: %d added, %d replaced, %d reused", &s.Added, &s.Replaced, &s.Reused)
		case strings.HasPrefix(strings.TrimSpace(line), "Bytes sent:"):
			mustScan(t, fields[2], "%d", &s.BytesSent)
		case (len(fields) == 8 || len(fields) == 9) && fields[5] == "sent" && fields[6] == "sha256":
			var size, sent int64
			mustScan(t, fields[2], "%d", &size)
			mustScan(t, fields[4], "%d", &sent)
			s.Files = append(s.Files, put.FileResult{
				Action:    fields[0],
				Path:      fields[1],
				Size:      size,
				SHA256:    fields[7],
				BytesSent: sent,
				Reused:    len(fields) == 9 && fields[8] == "reused",
			})
		}
	}
	return s
}

func TestVolumesPutWritesProgressToStandardError(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	mustPut(t, r)
	if !strings.Contains(r.stderr, "files") || strings.Contains(r.stdout, "files,") {
		t.Fatalf("progress belongs on stderr only: stderr %q stdout %q", r.stderr, r.stdout)
	}
	if !strings.Contains(r.stderr, "confirmed in ") || !strings.Contains(r.stderr, "Mbit/s") || strings.Contains(r.stdout, "Mbit/s") {
		t.Fatalf("transfer timing belongs on stderr only: stderr %q stdout %q", r.stderr, r.stdout)
	}
}

func TestVolumesPutStopsWhenAFileChangesDuringTheUpload(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	dir := newTree(t, testTree)
	mustPut(t, f.run(formatJSON, false, testVolume, dir))
	_, digest := f.volume("", testVolume)
	before, _ := f.volume("", testVolume)

	changed := filepath.Join(dir, "unet", "weights.bin")
	writeTree(t, dir, map[string]string{"unet/weights.bin": strings.Repeat("x", 70000)})
	f.onDeclare = func() {
		// After put hashed the file and before it finishes uploading it.
		future := time.Now().Add(time.Hour)
		if err := os.WriteFile(changed, []byte(strings.Repeat("y", 70001)), 0o600); err != nil {
			t.Error(err)
		}
		_ = os.Chtimes(changed, future, future)
	}
	r := f.run(formatJSON, false, testVolume, dir)
	requireOneLine(t, r.err, "weights.bin", "changed")
	after, afterDigest := f.volume("", testVolume)
	if afterDigest != digest || !maps.Equal(before, after) {
		t.Fatal("a failed put changed the Volume")
	}

	f.onDeclare = nil
	again := mustPut(t, f.run(formatJSON, false, testVolume, dir))
	if actions(again)["unet/weights.bin"] != put.ActionReplaced || again.Replaced != 1 {
		t.Fatalf("rerun = %+v, want the changed file replaced", again)
	}
}

// lookupCall is the call that looks up the API key's organization.
const lookupCall = "GET " + fakeKeyOrganizationPath

func TestVolumesPutWithoutAnOrganizationUsesTheAPIKeysOrganization(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	t.Setenv("RUNWARE_ORGANIZATION", "")
	mustPut(t, f.run(formatJSON, false, testVolume, newTree(t, testTree)))
	if calls := f.callLog(); !slices.Contains(calls, lookupCall) {
		t.Fatalf("put did not look up the API key's organization: %v", calls)
	}
}

// TestVolumesPutWithAServerlessOnlyKeyNeedsNoConfiguration: a key without
// access to inference tasks still learns its organization, with nothing set.
func TestVolumesPutWithAServerlessOnlyKeyNeedsNoConfiguration(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.inferenceRefused = true
	t.Setenv("RUNWARE_ORGANIZATION", "")
	mustPut(t, f.run(formatJSON, false, testVolume, newTree(t, testTree)))
	if calls := f.callLog(); !slices.Contains(calls, lookupCall) || slices.Contains(calls, "POST "+fakeInferencePath) {
		t.Fatalf("calls = %v, want the organization route and no inference task", calls)
	}
}

// TestVolumesPutWithoutServerlessAccessSaysSo: a valid key without Serverless
// access learns its organization, then gets a line about its access, not the
// hint to check its credentials.
func TestVolumesPutWithoutServerlessAccessSaysSo(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.serverlessRefused = true
	t.Setenv("RUNWARE_ORGANIZATION", "")
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil {
		t.Fatal("put succeeded without Serverless access")
	}
	printed := printedError(t, r.err)
	if !strings.Contains(printed, "does not have the serverless scope") || !strings.Contains(printed, "Give the API key Serverless access") || strings.Contains(printed, "Authentication failed") {
		t.Fatalf("printed %q, want the reason and the fix for Serverless access", printed)
	}
	if calls := f.callLog(); !slices.Contains(calls, lookupCall) {
		t.Fatalf("calls = %v, want the organization looked up before the refusal", calls)
	}
}

// TestVolumesPutLookupLeavesNoTrace: with --debug the lookup prints no API
// key, and the organization it found is never written to the config, so a
// later put looks it up again rather than trusting an earlier answer.
func TestVolumesPutLookupLeavesNoTrace(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	t.Setenv("RUNWARE_ORGANIZATION", "")

	r := f.run(formatJSON, true, testVolume, newTree(t, testTree))

	mustPut(t, r)
	if strings.Contains(r.stderr, "test-key") || strings.Contains(r.stdout, "test-key") {
		t.Fatal("--debug output shows the API key")
	}
	saved, err := os.ReadFile(config.ConfigPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "organization") || strings.Contains(string(saved), f.keyOrg.String()) {
		t.Fatalf("the config holds the looked-up organization: %q", saved)
	}
	if again := f.run(formatJSON, false, testVolume, newTree(t, testTree)); again.err != nil || strings.Count(strings.Join(f.callLog(), "\n"), lookupCall) != 2 {
		t.Fatalf("second put: %v, calls %v; want a second lookup", again.err, f.callLog())
	}
}

func TestVolumesPutWithAnOrganizationMakesNoLookup(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.lookupFails = true
	mustPut(t, f.run(formatJSON, false, testVolume, newTree(t, testTree)))
	if calls := f.callLog(); slices.Contains(calls, lookupCall) {
		t.Fatalf("put looked up the organization with one configured: %v", calls)
	}
}

func TestVolumesPutWithoutAnOrganizationSaysWhereToSetIt(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.lookupFails = true
	t.Setenv("RUNWARE_ORGANIZATION", "")
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	requireOneLine(t, r.err, "API key belongs to", "answered HTTP 503", "run put again", "skip the lookup", "RUNWARE_ORGANIZATION", "config.yaml")
	if strings.Contains(printedError(t, r.err), "try again later") {
		t.Fatalf("the error prints the lookup's reply: %v", r.err)
	}
	if strings.Contains(r.err.Error(), "test-key") || strings.Contains(printedError(t, r.err), "test-key") {
		t.Fatalf("the error shows the API key: %v", r.err)
	}
	if calls := f.callLog(); len(calls) != 1 || !slices.Contains(calls, lookupCall) {
		t.Fatalf("put sent %v without an organization", calls)
	}
}

// TestVolumesPutWithoutAnOrganizationKeepsTheAPIKeyHint: a missing or refused
// API key fails the lookup with the CLI's hint about the key, not the one
// about the organization.
func TestVolumesPutWithoutAnOrganizationKeepsTheAPIKeyHint(t *testing.T) {
	cases := map[string]struct {
		key  string
		want []string
	}{
		"no API key":      {key: "", want: []string{"No API key configured", "runware auth login"}},
		"API key refused": {key: "another-key", want: []string{"Authentication failed", "runware auth status"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPutFake(t)
			f.newVolume("", testVolume)
			t.Setenv("RUNWARE_ORGANIZATION", "")
			t.Setenv("RUNWARE_API_KEY", tc.key)
			r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
			printed := printedError(t, r.err)
			for _, want := range tc.want {
				if !strings.Contains(printed, want) {
					t.Errorf("printed %q, want it to hold %q", printed, want)
				}
			}
			if strings.Contains(printed, "RUNWARE_ORGANIZATION") {
				t.Errorf("printed %q, want no hint about the organization", printed)
			}
			if calls := f.callLog(); slices.ContainsFunc(calls, func(c string) bool { return c != lookupCall }) {
				t.Fatalf("put sent %v after the lookup failed", calls)
			}
		})
	}
}

// TestVolumesPutPrintsTheLookupsOtherRefusal: a lookup refused for a reason
// other than the key, such as the caller's IP address, prints the API's
// reason, and no hint about the organization, which would not fix it.
func TestVolumesPutPrintsTheLookupsOtherRefusal(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.lookupIPRefused = true
	t.Setenv("RUNWARE_ORGANIZATION", "")
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	printed := printedError(t, r.err)
	if !strings.Contains(printed, "The IP address is not allowed for this API key.") || !strings.Contains(printed, "unauthorizedIpAddress") {
		t.Errorf("printed %q, want the API's reason", printed)
	}
	if errors.Is(r.err, put.ErrNoOrganization) || strings.Contains(printed, "RUNWARE_ORGANIZATION") || strings.Contains(printed, "skip the lookup") {
		t.Errorf("printed %q, want no hint about the organization", printed)
	}
	if calls := f.callLog(); len(calls) != 1 || !slices.Contains(calls, lookupCall) {
		t.Fatalf("put sent %v after the lookup was refused", calls)
	}
}

// TestVolumesPutInterruptedDuringTheLookupIsAnInterrupt: the error keeps
// context.Canceled, which the CLI exits on as an interrupt.
func TestVolumesPutInterruptedDuringTheLookupIsAnInterrupt(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	t.Setenv("RUNWARE_ORGANIZATION", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := f.runContext(ctx, formatJSON, false, testVolume, newTree(t, testTree))
	if !errors.Is(r.err, context.Canceled) || errors.Is(r.err, put.ErrNoOrganization) {
		t.Fatalf("error = %v, want the interrupt", r.err)
	}
}

func TestVolumesPutRefusesAStatementBeforeDeclaring(t *testing.T) {
	cases := map[string]func(t *testing.T, f *putFake){
		"another organization": func(t *testing.T, _ *putFake) {
			t.Setenv("RUNWARE_ORGANIZATION", "8d1f6c1e-2c64-4c9e-9a51-6c0f3a1d7b2e")
		},
		"another organization than the API key's": func(t *testing.T, f *putFake) {
			t.Setenv("RUNWARE_ORGANIZATION", "")
			f.keyOrg = uuid.MustParse("8d1f6c1e-2c64-4c9e-9a51-6c0f3a1d7b2e")
		},
		"expired statement": func(_ *testing.T, f *putFake) { f.notAfter = time.Now().Add(-time.Minute) },
		"invalid signature": func(_ *testing.T, f *putFake) { f.badSignature = true },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPutFake(t)
			f.newVolume("", testVolume)
			setup(t, f)
			r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
			requireOneLine(t, r.err, "key-pair statement refused")
			calls := f.callLog()
			if hasCall(calls, "POST", "/uploads") {
				t.Fatalf("put opened or declared after a refused statement: %v", calls)
			}
		})
	}
}

// TestVolumesPutBlamesTheAPIKeyOnlyForAnAPIRefusal: a 401 from the Volumes API
// prints the CLI's hint about the API key, and a 401 for one part (a refused
// part token) does not.
func TestVolumesPutBlamesTheAPIKeyOnlyForAnAPIRefusal(t *testing.T) {
	t.Run("API key refused", func(t *testing.T) {
		f := newPutFake(t)
		f.newVolume("", testVolume)
		t.Setenv("RUNWARE_API_KEY", "another-key")
		r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
		if r.err == nil {
			t.Fatal("put succeeded with the API key refused")
		}
		if printed := printedError(t, r.err); !strings.Contains(printed, "Authentication failed") || !strings.Contains(printed, "runware auth status") {
			t.Fatalf("printed %q, want the hint about the API key", printed)
		}
	})
	t.Run("part token refused", func(t *testing.T) {
		f := newPutFake(t)
		f.newVolume("", testVolume)
		f.refusePart = true
		f.partRefusalStatus = http.StatusUnauthorized
		r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
		if r.err == nil {
			t.Fatal("put succeeded with every part refused")
		}
		if msg := r.err.Error(); strings.Contains(msg, "API key") || !strings.Contains(msg, "part token was refused") {
			t.Fatalf("error = %q, want the part refusal and no word about the API key", msg)
		}
		if printed := printedError(t, r.err); strings.Contains(printed, "Authentication failed") || strings.Contains(printed, "auth status") {
			t.Fatalf("printed %q, want no word about the API key", printed)
		}
	})
}

// TestVolumesPutPrintsAnAPIRefusalWithItsFields: a Volumes API refusal prints
// like any other serverless error, with the API's code and problem type, and
// keeps the step that failed in its message.
func TestVolumesPutPrintsAnAPIRefusalWithItsFields(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.refuseOpenStatus = http.StatusForbidden
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil {
		t.Fatal("put succeeded with the session refused")
	}
	got := printedJSONError(t, r.err)
	if got["code"] != "forbidden" || got["problemType"] != fakeProblemBase+"refused" {
		t.Errorf("printed fields %v, want the API's code and problem type", got)
	}
	if msg, _ := got["message"].(string); !strings.Contains(msg, "open the upload") || !strings.Contains(msg, "the session was refused") {
		t.Errorf("printed message %q, want the step and the API's detail", msg)
	}
	if text := printedError(t, r.err); !strings.Contains(text, "code=forbidden") {
		t.Errorf("printed %q, want the API's code", text)
	}
}

// printedJSONError is the one error the CLI prints for err with --format json.
func printedJSONError(t *testing.T, err error) map[string]any {
	t.Helper()
	var structured bytes.Buffer
	cmdutil.PrintErrorTo(log.New(io.Discard), &structured, output.FormatJSON, err)
	var printed errorOutput
	if jerr := json.Unmarshal(structured.Bytes(), &printed); jerr != nil || len(printed.Errors) != 1 {
		t.Fatalf("printed %s, want one error (%v)", structured.String(), jerr)
	}
	return printed.Errors[0]
}

// TestVolumesPutPrintsALimitRefusalWithItsFields: a limit the API names keeps
// the API's fields under the engine's explanation of the limit.
func TestVolumesPutPrintsALimitRefusalWithItsFields(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.maxFileBytes = 10000
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil {
		t.Fatal("put succeeded over the file size limit")
	}
	got := printedJSONError(t, r.err)
	msg, _ := got["message"].(string)
	if got["code"] != "conflict" || !strings.HasSuffix(fmt.Sprint(got["problemType"]), "volume-limit-exceeded") || !strings.Contains(msg, "over the limit of 10000 bytes") {
		t.Errorf("printed %v, want the API's code and problem type and the engine's explanation in the message", got)
	}
}

// TestVolumesPutPrintsTheCauseNotTheAbort: when the abort after a failure is
// refused too, the printed fields are the failure's, not the abort's.
func TestVolumesPutPrintsTheCauseNotTheAbort(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.refusePart = true
	f.refuseAbortStatus = http.StatusUnauthorized
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil {
		t.Fatal("put succeeded with every part refused")
	}
	if !strings.Contains(r.err.Error(), "could not confirm the upload was aborted") {
		t.Fatalf("error %q does not say the abort failed, so this test proves nothing", r.err)
	}
	if got := printedJSONError(t, r.err); got["code"] != nil {
		t.Errorf("printed %v, want no API code: the abort's refusal is not the failure", got)
	}
	if text := printedError(t, r.err); strings.Contains(text, "Authentication failed") || !strings.Contains(text, "part token was refused") {
		t.Errorf("printed %q, want the part refusal and no word about the API key", text)
	}
}

// TestVolumesPutKeepsTheLineBesideTheAuthHint: when the key is revoked during
// an upload, the text format prints the step that failed and the failed abort
// with the hint about the API key, and JSON keeps the API's code.
func TestVolumesPutKeepsTheLineBesideTheAuthHint(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	f.onDeclare = func() { f.keyRevoked = true }
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil {
		t.Fatal("put succeeded with the key revoked")
	}
	text := printedError(t, r.err)
	for _, want := range []string{r.err.Error(), "could not confirm the upload was aborted", "Authentication failed", "runware auth status"} {
		if !strings.Contains(text, want) {
			t.Errorf("printed %q, want it to hold %q", text, want)
		}
	}
	if got := printedJSONError(t, r.err); got["code"] == nil {
		t.Errorf("printed %v, want the API's code", got)
	}
}

// TestVolumesPutBlamesTheFailureNotTheAbortFor404: a failure whose abort is
// answered 404 says nothing about the Volume being missing; the 404 is the
// abort's, not the failure's. The session-wide failure is the case where the
// abort's 404 would otherwise be read as the Volume's.
func TestVolumesPutBlamesTheFailureNotTheAbortFor404(t *testing.T) {
	cases := map[string]struct {
		setup func(f *putFake)
		want  string
	}{
		"refused part": {
			setup: func(f *putFake) { f.refusePart = true },
			want:  "part token was refused",
		},
		"session-wide failure": {
			setup: func(f *putFake) { f.shortDeclaration = true },
			want:  "answers for",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPutFake(t)
			f.newVolume("", testVolume)
			tc.setup(f)
			f.refuseAbortStatus = http.StatusNotFound
			r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
			if r.err == nil {
				t.Fatal("put succeeded")
			}
			if !strings.Contains(r.err.Error(), "could not confirm the upload was aborted") {
				t.Fatalf("error %q does not say the abort failed, so this test proves nothing", r.err)
			}
			if text := printedError(t, r.err); strings.Contains(text, "was not found") || !strings.Contains(text, tc.want) {
				t.Errorf("printed %q, want %q and no word about a missing Volume", text, tc.want)
			}
		})
	}
}

func TestVolumesPutRefusalsAreOneActionableLine(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *putFake, dir string)
		args  []string
		wants []string
		// avoid is text the error must not hold.
		avoid []string
		// refusal is a case whose error is the refusal for an organization
		// without Shared Volumes.
		refusal bool
	}{
		{
			name:  "Volume not found",
			args:  []string{testMissingVolume},
			wants: []string{testMissingVolume, testNotFound, testEnvFlag, "whether it was renamed with 'volumes update --name' ('runware serverless volumes list' lists them)", "volumes create " + testMissingVolume},
			avoid: []string{testNotEnabled, "does not exist"},
		},
		{
			name:    "Volumes not available to the organization",
			setup:   func(f *putFake, _ string) { f.noAccess = true },
			wants:   testRefusalWants,
			avoid:   []string{"was not found"},
			refusal: true,
		},
		{
			name:  "Volume not found and settings unreadable",
			args:  []string{testMissingVolume},
			setup: func(f *putFake, _ string) { f.settingsStatus = http.StatusInternalServerError },
			wants: []string{testMissingVolume, testNotFound, "or Shared Volumes are not available", testEnvFlag},
		},
		{
			// An unknown environment answers 404 too, so the line does not
			// say the environment exists and only the Volume is missing.
			name:  "Volume not found in an unknown environment",
			args:  []string{testMissingVolume, testEnvFlag, "no-such-env"},
			wants: []string{testMissingVolume, testNotFound, "that environment does not exist", testEnvFlag},
			avoid: []string{testNotEnabled},
		},
		{
			name:  "Volume not found in a known environment",
			args:  []string{testMissingVolume, testEnvFlag, testEnvironment},
			setup: func(f *putFake, _ string) { f.environments = []string{testEnvironment} },
			wants: []string{testMissingVolume, testNotFound, "environment " + testEnvironment, testEnvFlag, "volumes create " + testMissingVolume + " --env " + testEnvironment},
			avoid: []string{testNotEnabled, "does not exist"},
		},
		{
			name:  "Volume gone by the declaration",
			setup: func(f *putFake, _ string) { f.missingOnDeclare = true },
			wants: []string{testVolume, testNotFound},
			avoid: []string{testNotEnabled, "may have been renamed"},
		},
		{
			// The Volume answers 404 by its old name once renamed, so the
			// upload's next call and its abort both fail; the line says why.
			name:  "Volume renamed during the upload",
			setup: func(f *putFake, _ string) { f.renamedOnDeclare = true },
			wants: []string{testVolume, "after the upload started", "may have been renamed with 'volumes update --name'", "check with 'runware serverless volumes list'", "run put again with the new name"},
			avoid: []string{testNotEnabled, "create it first"},
		},
		{
			// A file's own call is usually the first to meet the rename.
			name:  "Volume renamed during a file's completion",
			setup: func(f *putFake, _ string) { f.renamedOnComplete = true },
			wants: []string{testVolume, "after the upload started", "may have been renamed with 'volumes update --name'"},
			avoid: []string{testNotEnabled},
		},
		{
			// Volumes made unavailable during the upload answer 404 too; the line
			// names that cause, not a rename.
			name:    "Volumes made unavailable during the upload",
			setup:   func(f *putFake, _ string) { f.noAccessOnDeclare = true },
			wants:   []string{testNotEnabled, "volumes settings"},
			avoid:   []string{"renamed"},
			refusal: true,
		},
		{
			name:  "file unknown at its completion",
			setup: func(f *putFake, _ string) { f.missingOnComplete = true },
			wants: []string{"complete the file", "file not found"},
			avoid: []string{testNotEnabled, "was not found"},
		},
		{
			name:  "file over maxFileBytes",
			setup: func(f *putFake, _ string) { f.maxFileBytes = 10000 },
			wants: []string{"weights.bin", "maxFileBytes", "10000"},
		},
		{
			name: "Volume over maxFilesPerVolume",
			setup: func(f *putFake, _ string) {
				f.limitOnDeclare = &fakeLimit{
					name: "maxFilesPerVolume",
					cap:  3,
				}
			},
			wants: []string{"maxFilesPerVolume", "3"},
		},
		{
			name: "new content over maxStoredBytes",
			setup: func(f *putFake, _ string) {
				f.limitOnDeclare = &fakeLimit{
					name: "maxStoredBytes",
					cap:  5000,
				}
			},
			wants: []string{"maxStoredBytes", "5000"},
		},
		{
			name: "a file in the Volume is a directory in the upload",
			setup: func(f *putFake, _ string) {
				f.volumes["/"+testVolume].files["unet"] = put.VolumeFile{
					Path:   "unet",
					Mode:   0o444,
					Size:   1,
					SHA256: sha256Hex("u"),
				}
			},
			wants: []string{"weights.bin", "a file and a directory"},
		},
		{
			name:  "upload session no longer open",
			setup: func(f *putFake, _ string) { f.closeOnDeclare = true },
			wants: []string{"no longer open", "run put again"},
		},
		{
			name:  "upload session closed before a file completes",
			setup: func(f *putFake, _ string) { f.closeOnComplete = true },
			wants: []string{"no longer open", "run put again"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPutFake(t)
			f.newVolume("", testVolume)
			dir := newTree(t, testTree)
			if tc.setup != nil {
				tc.setup(f, dir)
			}
			args := tc.args
			if args == nil {
				args = []string{testVolume}
			}
			r := f.run(formatJSON, false, append(args, dir)...)
			requireOneLine(t, r.err, tc.wants...)
			for _, avoid := range tc.avoid {
				if r.err != nil && strings.Contains(r.err.Error(), avoid) {
					t.Errorf("error %q holds %q", r.err, avoid)
				}
			}
			if tc.refusal && r.err != nil {
				requireRefusalWording(t, r.err.Error())
			}
		})
	}
}

func TestVolumesPutPrintsNoSecret(t *testing.T) {
	cases := map[string]func(f *putFake){
		"successful upload":  func(*putFake) {},
		"refused part":       func(f *putFake) { f.refusePart = true },
		"refused completion": func(f *putFake) { f.refuseComplete = true },
	}
	for name, setup := range cases {
		for _, verbose := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s verbose=%t", name, verbose), func(t *testing.T) {
				f := newPutFake(t)
				f.newVolume("", testVolume)
				setup(f)
				out := f.run("table", verbose, testVolume, newTree(t, testTree)).output()
				for _, marker := range []string{markerToken, markerAck, markerURL} {
					if strings.Contains(out, marker) {
						t.Errorf("output shows %s:\n%s", marker, out)
					}
				}
				for _, secret := range f.sentSecrets() {
					if secret != "" && strings.Contains(out, secret) {
						t.Errorf("output shows a sealed key or encapsulation:\n%s", out)
					}
				}
				if verbose && !strings.Contains(out, "serverless response") {
					t.Error("the verbose run logged no response, so it checked nothing")
				}
				if verbose && !strings.Contains(out, "volume part upload") {
					t.Error("the verbose run logged no part upload, so it checked nothing")
				}
			})
		}
	}
}

// TestVolumesPutStopsWhenTheKeySetupFails: a put whose statement keys cannot be
// set up fails with that error before any request reaches the Volumes API.
func TestVolumesPutStopsWhenTheKeySetupFails(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	newVolumeKeys = func(string, string) (put.Keys, error) {
		return nil, errors.New("the statement keys could not be set up")
	}
	r := f.run(formatJSON, false, testVolume, newTree(t, testTree))
	if r.err == nil || !strings.Contains(r.err.Error(), "the statement keys could not be set up") {
		t.Fatalf("err = %v, want the key setup error", r.err)
	}
	if calls := f.callLog(); len(calls) != 0 {
		t.Fatalf("requests reached the Volumes API: %v", calls)
	}
}

// TestNewVerifiedVolumeKeysPassesAVerifierErrorOn: newVerifiedVolumeKeys returns
// the error NewVerifier gives, here for a missing state directory.
func TestNewVerifiedVolumeKeysPassesAVerifierErrorOn(t *testing.T) {
	keys, err := newVerifiedVolumeKeys("https://api.example.com", "")
	if err == nil || keys != nil {
		t.Fatalf("keys = %v, err = %v, want the verifier's error", keys, err)
	}
}

func TestVolumesPutKeepsItsStateInTheConfigVolumesDirectory(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	mustPut(t, f.run(formatJSON, false, testVolume, newTree(t, testTree)))
	state := filepath.Join(f.home, ".runware", volumesStateDir)
	if _, err := os.Stat(filepath.Join(state, "hashes.json")); err != nil {
		t.Errorf("hashes.json is not in %s: %v", state, err)
	}
	// The statement verifier keeps its sequence record in the directory it is given.
	if dirs := f.keysDirs; len(dirs) != 1 || dirs[0] != state {
		t.Errorf("the statement keys were given %v, want [%s]", dirs, state)
	}
	// The keys are chosen for the API host the uploads go to.
	if urls := f.keysBaseURLs; len(urls) != 1 || urls[0] != f.api.URL {
		t.Errorf("the statement keys were chosen for %v, want [%s]", urls, f.api.URL)
	}
	// The part transport's upload host check is made for the same API host.
	if urls := f.transportBaseURLs; len(urls) != 1 || urls[0] != f.api.URL {
		t.Errorf("the part transport was made for %v, want [%s]", urls, f.api.URL)
	}

	// The journal of an upload in progress is there too.
	var journals []string
	f.onDeclare = func() {
		entries, _ := os.ReadDir(filepath.Join(state, "uploads"))
		for _, e := range entries {
			journals = append(journals, e.Name())
		}
	}
	mustPut(t, f.run(formatJSON, false, testVolume, newTree(t, map[string]string{"other.bin": "o"})))
	if len(journals) == 0 {
		t.Fatalf("no upload journal under %s while the upload ran", filepath.Join(state, "uploads"))
	}
}

func mustScan(t *testing.T, s, format string, args ...any) {
	t.Helper()
	if _, err := fmt.Sscanf(s, format, args...); err != nil {
		t.Fatalf("scan %q as %q: %v", s, format, err)
	}
}

// TestVolumesPutResumesAnInterruptedUpload: an interrupted put keeps its
// session and says how to resume; the same command then continues that
// session without a new statement, sends no acknowledged part again, and logs
// no secret at debug level.
func TestVolumesPutResumesAnInterruptedUpload(t *testing.T) {
	f := newPutFake(t)
	f.newVolume("", testVolume)
	dir := newTree(t, testTree)
	uploads := filepath.Join(f.home, ".runware", volumesStateDir, "uploads")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The first file completion means that file's parts are all acknowledged.
	// The interrupt also revokes the first run's part tokens: a part request
	// still in flight would otherwise be acknowledged after the count below
	// and be counted as sent by the resume, which renews its targets.
	sentBefore := 0
	f.onCompleteFile = func() {
		cancel()
		clear(f.tokens)
		sentBefore = len(f.acks)
		f.onCompleteFile = nil
	}

	first := f.runContext(ctx, formatJSON, false, testVolume, dir)

	f.mu.Lock()
	var states []string
	for _, up := range f.uploads {
		states = append(states, up.state)
	}
	f.mu.Unlock()
	requireOneLine(t, first.err, "run put again with the same paths to resume")
	if !errors.Is(first.err, context.Canceled) || !cmdutil.IsResumable(first.err) {
		t.Fatalf("interrupt = %v, want an error that prints the resume instructions at exit 130", first.err)
	}
	if len(states) != 1 || states[0] != fakeOpen {
		t.Fatalf("sessions = %v, want one session left open", states)
	}
	if entries, err := os.ReadDir(uploads); err != nil || len(entries) != 1 {
		t.Fatalf("resume state = %v (%v), want one saved session", entries, err)
	}

	second := f.run(formatJSON, true, testVolume, dir)
	s := mustPut(t, second)

	if len(s.Files) != len(testTree) {
		t.Errorf("summary has %d files, want %d", len(s.Files), len(testTree))
	}
	files, _ := f.volume("", testVolume)
	if len(files) != len(testTree) {
		t.Errorf("the Volume holds %d files, want %d", len(files), len(testTree))
	}
	opens, statements, aborts := 0, 0, 0
	for _, c := range f.callLog() {
		switch {
		case strings.HasPrefix(c, "POST ") && strings.HasSuffix(c, "/uploads"):
			opens++
		case strings.HasPrefix(c, "GET /v1/volumes-key-pair"):
			statements++
		case strings.HasPrefix(c, "DELETE "):
			aborts++
		}
	}
	if opens != 1 || statements != 1 || aborts != 0 {
		t.Errorf("opens = %d, statements = %d, aborts = %d; want the resume to continue the one session", opens, statements, aborts)
	}
	f.mu.Lock()
	resent := len(f.acks) - sentBefore
	f.mu.Unlock()
	if resent >= len(testTree) {
		t.Errorf("the resume sent %d parts, want fewer than the %d files' parts", resent, len(testTree))
	}
	if entries, _ := os.ReadDir(uploads); len(entries) != 0 {
		t.Errorf("resume state left after completion: %v", entries)
	}
	out := second.output()
	if !strings.Contains(out, "resuming session") {
		t.Errorf("the verbose run did not log the resume:\n%s", out)
	}
	for _, marker := range []string{markerToken, markerAck, markerURL} {
		if strings.Contains(out, marker) {
			t.Errorf("output shows %s:\n%s", marker, out)
		}
	}
	for _, secret := range f.sentSecrets() {
		if secret != "" && strings.Contains(out, secret) {
			t.Errorf("output shows a sealed key or encapsulation:\n%s", out)
		}
	}
}
