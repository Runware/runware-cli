package serverless

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/log"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

const testWorkerID = "2ab2c491-26d6-40c1-a70e-f13b11de1eea"

// rolloutStub is a create whose build is ready and whose rollout the API ends
// with appStatus after initializingReads reads. While it rolls, the workers
// list answers worker; after it, the list is empty, as when the API has
// stopped the worker and a live list drops it.
type rolloutStub struct {
	t                 *testing.T
	initializingReads int
	appStatus         string
	worker            string

	mu    sync.Mutex
	reads int
}

func (s *rolloutStub) serve() {
	s.t.Helper()
	upload := newSourceUploadStub(s.t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upload(w, r) {
			return
		}
		appPath := testAppsPath + "/" + testAppID
		w.Header().Set("Content-Type", "application/json")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == appPath && s.reads == 0:
			s.reads++
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"Not Found","status":404}`)
		case r.Method == http.MethodPost && r.URL.Path == testAppsPath:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, s.app("initializing"))
		case r.Method == http.MethodGet && r.URL.Path == appPath:
			s.reads++
			if s.reads > s.initializingReads+1 {
				_, _ = io.WriteString(w, s.app(s.appStatus))
				return
			}
			_, _ = io.WriteString(w, s.app("initializing"))
		case r.Method == http.MethodGet && r.URL.Path == appPath+"/builds":
			_, _ = io.WriteString(w, `{"data":[{"id":"33333333-3333-3333-3333-333333333333","status":"ready","createdAt":"2026-07-30T12:00:00Z"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == appPath+"/workers":
			if got := r.URL.Query(); got.Get("versionId") != workersAllVersions || got.Get("state") != "live" {
				s.t.Errorf("workers query = %v, want versionId=all and state=live", got)
			}
			if s.worker == "" || s.reads > s.initializingReads+1 {
				_, _ = io.WriteString(w, `{"data":[],"summary":{"total":0}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":[`+s.worker+`],"summary":{"total":1}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/environments/"):
			_, _ = io.WriteString(w, `{"name":"production"}`)
		default:
			s.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	s.t.Cleanup(api.Close)
	s.t.Setenv("RUNWARE_API_KEY", "test-key")
	s.t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)
}

func (s *rolloutStub) app(status string) string {
	return strings.Replace(activeAppBody(""), `"status":"active"`, `"status":"`+status+`"`, 1)
}

func workerBody(status, reason string) string {
	return workerBodyAt(testWorkerID, status, reason, "2026-07-30T12:00:00Z")
}

func workerBodyAt(id, status, reason, createdAt string) string {
	return `{"id":"` + id + `","appId":"` + testAppID + `","versionId":"` + newVersionID + `","status":"` + status +
		`","statusReason":"` + reason + `","gpuCount":1,"createdAt":"` + createdAt + `","updatedAt":"` + createdAt + `"}`
}

// watchPolls runs observe once per workers list body and returns the cause
// after each.
func watchPolls(t *testing.T, lists ...string) []string {
	t.Helper()
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("limit"); got != "100" {
			t.Errorf("limit = %q, want 100", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[`+lists[n]+`],"summary":{"total":0}}`)
		n++
	}))
	t.Cleanup(srv.Close)
	watch := &workerWatch{client: serverlessapi.NewClient("test-key", srv.URL, slog.Default()), appID: testAppID}
	causes := make([]string, 0, len(lists))
	for range lists {
		watch.observe(context.Background())
		causes = append(causes, watch.cause())
	}
	return causes
}

const testOlderWorkerID = "11111111-26d6-40c1-a70e-f13b11de1eea"

// A worker in trouble behind a full page of healthy ones is still found: the
// watch follows the cursor with the same filters.
func TestWorkerWatchReadsEveryPage(t *testing.T) {
	var cursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("versionId") != workersAllVersions || q.Get("state") != "live" || q.Get("limit") != "100" {
			t.Errorf("query = %v, want the same filters on every page", q)
		}
		cursors = append(cursors, q.Get("cursor"))
		w.Header().Set("Content-Type", "application/json")
		if q.Get("cursor") == "" {
			_, _ = io.WriteString(w, `{"data":[`+workerBodyAt(testOlderWorkerID, "ready", "", "2026-07-30T13:00:00Z")+`],"nextCursor":"`+testLogCursor+`","summary":{"total":2}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[`+workerBody("unhealthy", "fetch-failed")+`],"summary":{"total":2}}`)
	}))
	t.Cleanup(srv.Close)
	watch := &workerWatch{client: serverlessapi.NewClient("test-key", srv.URL, slog.Default()), appID: testAppID}
	watch.observe(context.Background())
	if want := "worker " + testWorkerID + " is unhealthy: fetch-failed"; watch.cause() != want {
		t.Fatalf("cause = %q, want %q", watch.cause(), want)
	}
	if len(cursors) != 2 || cursors[1] != testLogCursor {
		t.Fatalf("cursors = %q, want the first page then the next cursor", cursors)
	}
}

// A failed start is the cause before a newer worker still waiting for disk,
// which the rollout keeps waiting on.
func TestWorkerWatchPrefersAnUnhealthyWorkerToOneShortOfDisk(t *testing.T) {
	causes := watchPolls(t, workerBodyAt(testOlderWorkerID, "unhealthy", "fetch-failed", "2026-07-30T11:00:00Z")+","+
		workerBodyAt(testWorkerID, "pulling", "volume-disk-short", "2026-07-30T12:00:00Z"))
	if want := "worker " + testOlderWorkerID + " is unhealthy: fetch-failed"; causes[0] != want {
		t.Fatalf("cause = %q, want %q", causes[0], want)
	}
}

// A worker the API is stopping keeps its cause, also beside other healthy
// workers: its reason is then the stop, not why it failed.
func TestWorkerWatchKeepsTheCauseOfAWorkerBeingStopped(t *testing.T) {
	healthy := workerBodyAt(testOlderWorkerID, "ready", "", "2026-07-30T11:00:00Z")
	causes := watchPolls(t, workerBody("unhealthy", "fetch-failed"), workerBody("stopping", "stop-requested")+","+healthy, healthy)
	if want := "worker " + testWorkerID + " is unhealthy: fetch-failed"; causes[1] != want || causes[2] != want {
		t.Fatalf("causes = %q, want %q kept", causes, want)
	}
}

// Of two workers in the same trouble the newest is the cause: during an update
// an older one can be the outgoing version's.
func TestWorkerWatchTakesTheNewestWorkerInTrouble(t *testing.T) {
	causes := watchPolls(t, workerBodyAt(testOlderWorkerID, "unhealthy", "init-container-failed", "2026-07-30T11:00:00Z")+","+
		workerBodyAt(testWorkerID, "unhealthy", "fetch-failed", "2026-07-30T12:00:00Z"))
	if want := "worker " + testWorkerID + " is unhealthy: fetch-failed"; causes[0] != want {
		t.Fatalf("cause = %q, want %q", causes[0], want)
	}
}

// A worker that recovers is not blamed later; an empty list, the API having
// stopped the worker, keeps the cause.
func TestWorkerWatchForgetsARecoveredWorkerButNotAStoppedOne(t *testing.T) {
	causes := watchPolls(t, workerBody("unhealthy", "fetch-failed"), workerBody("ready", ""), "")
	if causes[0] == "" || causes[1] != "" || causes[2] != "" {
		t.Fatalf("causes = %q, want trouble, then none after the recovery", causes)
	}
	causes = watchPolls(t, workerBody("unhealthy", "fetch-failed"), "")
	if causes[1] != causes[0] || causes[1] == "" {
		t.Fatalf("causes = %q, want the trouble kept once the list is empty", causes)
	}
}

func runWaitedDeploy(t *testing.T, extra ...string) (stderr string, err error) {
	t.Helper()
	cmd := newDeployCmd(log.New(io.Discard))
	var buf bytes.Buffer
	cmd.SetErr(&buf)
	cmd.PersistentFlags().String("format", testTableFormat, "")
	cmd.SetArgs(append(sourceArgs(t, testGPUTypeFlag, testGPUType, "--wait", "--poll-interval", "1ms"), extra...))
	_, err = captureStdout(t, cmd.Execute)
	return buf.String(), err
}

// A rollout that fails on a worker's Volume preparation says why: the builds
// hold no error, and by the end the API has stopped the worker, so the reason
// is the one --wait read while the worker was unhealthy.
func TestDeployWaitReportsTheWorkerReasonOfAFailedRollout(t *testing.T) {
	stub := &rolloutStub{t: t, initializingReads: 3, appStatus: string(serverlessapi.AppStatusFailed), worker: workerBody("unhealthy", "fetch-failed")}
	stub.serve()

	stderr, err := runWaitedDeploy(t)
	want := "worker " + testWorkerID + " is unhealthy: fetch-failed"
	if err == nil || !strings.Contains(err.Error(), "failed: "+want) {
		t.Fatalf("err = %v, want the worker's reason", err)
	}
	if !strings.Contains(err.Error(), "apps workers "+testAppID+" --version all") {
		t.Fatalf("err = %v, want the workers command", err)
	}
	// The wait reads the same trouble on several polls and prints it once.
	if line := "Application " + testAppID + ": " + want + "\n"; strings.Count(stderr, line) != 1 {
		t.Fatalf("stderr = %q, want %q once", stderr, line)
	}
}

// A worker waiting for disk is pulling, not unhealthy, while the wait may still
// end; a --wait that runs out first names it.
func TestDeployWaitTimeoutNamesAWorkerShortOfDisk(t *testing.T) {
	stub := &rolloutStub{t: t, initializingReads: 1 << 30, appStatus: string(serverlessapi.AppStatusFailed), worker: workerBody("pulling", "volume-disk-short")}
	stub.serve()

	_, err := runWaitedDeploy(t, "--timeout", "1s")
	if err == nil || !strings.Contains(err.Error(), "timed out waiting for application "+testAppID) ||
		!strings.Contains(err.Error(), "last seen: worker "+testWorkerID+" is pulling: volume-disk-short") {
		t.Fatalf("err = %v, want the timeout and the worker short of disk", err)
	}
}

// Without a worker in trouble a failed rollout keeps pointing at the builds,
// and a preparing worker is not trouble.
func TestDeployWaitWithoutWorkerTroubleKeepsTheBuildsHint(t *testing.T) {
	stub := &rolloutStub{t: t, initializingReads: 2, appStatus: string(serverlessapi.AppStatusFailed), worker: workerBody("pulling", "volume-preparing")}
	stub.serve()

	stderr, err := runWaitedDeploy(t)
	if err == nil || !strings.Contains(err.Error(), "inspect builds with") || strings.Contains(err.Error(), "worker") {
		t.Fatalf("err = %v, want the builds hint only", err)
	}
	if strings.Contains(stderr, "volume-preparing") {
		t.Fatalf("stderr = %q, want no worker line for a preparing worker", stderr)
	}
}
