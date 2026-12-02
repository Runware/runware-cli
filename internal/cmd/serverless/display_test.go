package serverless

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/output"
)

const testTableFormat = "table"

const (
	testAppID       = "my-app"
	testEnvKey      = "MY_KEY"
	testEnvValue    = "hello"
	testGPUType     = "h100"
	testGPUTypeFlag = "--gpu-type"
	testEventType   = "error"
	// testEndpointPath and testOtherEndpointPath are two endpoint paths on one
	// app, so a set is never a single element.
	testEndpointPath      = "generate"
	testOtherEndpointPath = "embed"
)

func TestListPageParams(t *testing.T) {
	limit, cursor := listPageParams(0, "")
	if limit != nil || cursor != nil {
		t.Fatalf("expected nil params, got limit=%v cursor=%v", limit, cursor)
	}

	limit, cursor = listPageParams(25, "abc")
	if limit == nil || *limit != 25 {
		t.Fatalf("unexpected limit: %+v", limit)
	}
	if cursor == nil || *cursor != "abc" {
		t.Fatalf("unexpected cursor: %+v", cursor)
	}
}

func TestValidateListLimit(t *testing.T) {
	if err := validateListLimit(0); err != nil {
		t.Fatalf("unset limit: %v", err)
	}
	if err := validateListLimit(1); err != nil {
		t.Fatalf("limit 1: %v", err)
	}
	if err := validateListLimit(100); err != nil {
		t.Fatalf("limit 100: %v", err)
	}
	if err := validateListLimit(-1); err == nil {
		t.Fatal("expected error for limit -1")
	}
	if err := validateListLimit(101); err == nil {
		t.Fatal("expected error for limit 101")
	}
}

func TestParseAppSort(t *testing.T) {
	got, err := parseAppSort("")
	if err != nil || got != nil {
		t.Fatalf("unset sort: got=%v err=%v", got, err)
	}

	got, err = parseAppSort("name")
	if err != nil || got == nil || *got != "name" {
		t.Fatalf("name: got=%v err=%v", got, err)
	}

	got, err = parseAppSort("createdAt")
	if err != nil || got == nil || *got != "createdAt" {
		t.Fatalf("createdAt: got=%v err=%v", got, err)
	}

	for _, sort := range []string{"activity", "errorRate", "nope"} {
		_, err = parseAppSort(sort)
		if err == nil {
			t.Fatalf("expected error for sort %q", sort)
		}
		if !strings.Contains(err.Error(), "invalid --sort") || !strings.Contains(err.Error(), appListSortsHelp) {
			t.Fatalf("error %q should name the allowed sorts", err)
		}
	}
}

func TestParseAppStatus(t *testing.T) {
	got, err := parseAppStatus("")
	if err != nil || got != nil {
		t.Fatalf("unset status: got=%v err=%v", got, err)
	}

	got, err = parseAppStatus("active")
	if err != nil || got == nil || *got != "active" {
		t.Fatalf("active: got=%v err=%v", got, err)
	}

	_, err = parseAppStatus("nope")
	if err == nil {
		t.Fatal("expected error for status nope")
	}
	if !strings.Contains(err.Error(), "invalid --status") {
		t.Fatalf("error %q should mention invalid --status", err)
	}
}

func TestParseWorkerState(t *testing.T) {
	got, err := parseWorkerState("")
	if err != nil || got != nil {
		t.Fatalf("unset state: got=%v err=%v", got, err)
	}

	got, err = parseWorkerState("live")
	if err != nil || got == nil || *got != serverlessapi.WorkerStateFilterLive {
		t.Fatalf("live: got=%v err=%v", got, err)
	}

	got, err = parseWorkerState("all")
	if err != nil || got == nil || *got != serverlessapi.WorkerStateFilterAll {
		t.Fatalf("all: got=%v err=%v", got, err)
	}

	_, err = parseWorkerState("nope")
	if err == nil {
		t.Fatal("expected error for state nope")
	}
	if !strings.Contains(err.Error(), "invalid --state") {
		t.Fatalf("error %q should mention invalid --state", err)
	}
}

func TestParseWorkerStatus(t *testing.T) {
	got, err := parseWorkerStatus("")
	if err != nil || got != nil {
		t.Fatalf("unset status: got=%v err=%v", got, err)
	}

	got, err = parseWorkerStatus("ready")
	if err != nil || got == nil || *got != "ready" {
		t.Fatalf("ready: got=%v err=%v", got, err)
	}

	_, err = parseWorkerStatus("nope")
	if err == nil {
		t.Fatal("expected error for status nope")
	}
	if !strings.Contains(err.Error(), "invalid --status") {
		t.Fatalf("error %q should mention invalid --status", err)
	}
}

func TestExtraListCursorFlags(t *testing.T) {
	got := extraListCursorFlags("demo", testGPUType, "name", "active")
	want := "--query demo --gpu-type h100 --sort name --status active"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	got = extraListCursorFlags("", "", "", "active")
	if got != "--status active" {
		t.Fatalf("status only: got %q", got)
	}

	got = extraListCursorFlags("", "", "", "")
	if got != "" {
		t.Fatalf("empty: got %q", got)
	}

	got = extraListCursorFlags("my app", "", "", "")
	if got != `--query "my app"` {
		t.Fatalf("quoted query: got %q", got)
	}

	got = extraListCursorFlags("foo;bar", "", "", "")
	if got != `--query "foo;bar"` {
		t.Fatalf("quoted metacharacters: got %q", got)
	}
}

func TestExtraStatusCursorFlag(t *testing.T) {
	if got := extraStatusCursorFlag("ready"); got != "--status ready" {
		t.Fatalf("got %q", got)
	}
	if got := extraStatusCursorFlag(""); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestExtraWorkersCursorFlags(t *testing.T) {
	if got := extraWorkersCursorFlags("live", "ready", ""); got != "--state live --status ready" {
		t.Fatalf("both: got %q", got)
	}
	if got := extraWorkersCursorFlags("live", "", ""); got != "--state live" {
		t.Fatalf("state only: got %q", got)
	}
	if got := extraWorkersCursorFlags("", "ready", ""); got != "--status ready" {
		t.Fatalf("status only: got %q", got)
	}
	if got := extraWorkersCursorFlags("", "", "all"); got != "--version all" {
		t.Fatalf("version only: got %q", got)
	}
	if got := extraWorkersCursorFlags("live", "ready", "all"); got != "--state live --status ready --version all" {
		t.Fatalf("all three: got %q", got)
	}
	if got := extraWorkersCursorFlags("", "", ""); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestParseWorkersVersion(t *testing.T) {
	got, err := parseWorkersVersion("")
	if err != nil || got != "" {
		t.Fatalf("empty: got=%q err=%v", got, err)
	}
	got, err = parseWorkersVersion("ALL")
	if err != nil || got != "all" {
		t.Fatalf("all: got=%q err=%v", got, err)
	}
	id := "22222222-2222-2222-2222-222222222222"
	got, err = parseWorkersVersion(id)
	if err != nil || got != id {
		t.Fatalf("uuid: got=%q err=%v", got, err)
	}
	_, err = parseWorkersVersion("nope")
	if err == nil || !strings.Contains(err.Error(), "version ID or all") {
		t.Fatalf("typo: %v", err)
	}
}

func TestParseAppEventType(t *testing.T) {
	got, err := parseAppEventType("")
	if err != nil || got != nil {
		t.Fatalf("unset type: got=%v err=%v", got, err)
	}

	got, err = parseAppEventType(testEventType)
	if err != nil || got == nil || *got != testEventType {
		t.Fatalf("%s: got=%v err=%v", testEventType, got, err)
	}

	got, err = parseAppEventType("deploy")
	if err != nil || got == nil || *got != "deploy" {
		t.Fatalf("deploy: got=%v err=%v", got, err)
	}

	_, err = parseAppEventType("nope")
	if err == nil {
		t.Fatal("expected error for type nope")
	}
	if !strings.Contains(err.Error(), "invalid --type") {
		t.Fatalf("error %q should mention invalid --type", err)
	}
}

func TestExtraTypeCursorFlag(t *testing.T) {
	if got := extraTypeCursorFlag(testEventType); got != "--type "+testEventType {
		t.Fatalf("got %q", got)
	}
	if got := extraTypeCursorFlag(""); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestEventsResult_Rows(t *testing.T) {
	created := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	workerID := uuid.MustParse("44444444-4444-4444-4444-444444444444")
	endpointID := uuid.MustParse("66666666-6666-6666-6666-666666666666")
	r := eventsResult{
		{
			Id:         uuid.MustParse("55555555-5555-5555-5555-555555555555"),
			AppId:      testAppID,
			Type:       testEventType,
			Message:    "worker failed to start",
			WorkerId:   &workerID,
			EndpointId: &endpointID,
			CreatedAt:  &created,
		},
		{
			Id:      uuid.MustParse("77777777-7777-7777-7777-777777777777"),
			AppId:   testAppID,
			Type:    "audit",
			Message: "scale updated",
		},
	}

	wantHeaders := []string{colTime, colType, colMessage, colWorker, colEndpoint}
	if strings.Join(r.Headers(), ",") != strings.Join(wantHeaders, ",") {
		t.Fatalf("headers = %v, want %v", r.Headers(), wantHeaders)
	}

	rows := r.Rows()
	if len(rows) != 2 {
		t.Fatalf("row count %d, want 2", len(rows))
	}
	if rows[0][0] != "2026-07-30T12:00:00Z" || rows[0][1] != testEventType || rows[0][2] != "worker failed to start" {
		t.Errorf("first row = %v", rows[0])
	}
	if rows[0][3] != workerID.String() || rows[0][4] != endpointID.String() {
		t.Errorf("first row ids = %v", rows[0])
	}
	if rows[1][0] != "" || rows[1][3] != "" || rows[1][4] != "" {
		t.Errorf("optional fields should be blank when absent: %v", rows[1])
	}
	if rows[1][1] != "audit" || rows[1][2] != "scale updated" {
		t.Errorf("second row = %v", rows[1])
	}
}
func TestAppResult_IncludesConfiguration(t *testing.T) {
	gpu := testGPUType
	created := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	activeVersion := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	r := appResult{
		AppId:           testAppID,
		Environment:     testEnvironment,
		AppName:         testDisplayName,
		Status:          "active",
		ActiveVersionId: &activeVersion,
		CreatedAt:       created,
		UpdatedAt:       created,
		Configuration: serverlessapi.WorkerConfig{
			ComputeType:      "gpu",
			GpuType:          &gpu,
			GpusPerWorker:    1,
			MinWorkers:       0,
			MaxWorkers:       2,
			IdleTtlSecs:      60,
			ScalingDelaySecs: 10,
		},
	}
	if got := r.Headers(); len(got) != 2 || got[0] != colField || got[1] != colValue {
		t.Fatalf("headers: %v", got)
	}
	rows := r.Rows()
	createdAt := created.Format(time.RFC3339)
	want := map[string]any{
		colID:                  testAppID,
		colEnvironment:         testEnvironment,
		colName:                testDisplayName,
		colStatus:              "active",
		colHealth:              "unknown",
		colActiveVersion:       activeVersion.String(),
		colCreated:             createdAt,
		colUpdated:             createdAt,
		colComputeType:         "gpu",
		colGPUType:             testGPUType,
		colFallbackGPUType:     "",
		colGPUsPerWorker:       int32(1),
		colMinWorkers:          int32(0),
		colMaxWorkers:          int32(2),
		colMinAvailableWorkers: "",
		colAvailableWorkersPct: "",
		colIdleTTL:             int32(60),
		colScalingDelay:        int32(10),
		colEffectiveMaxWorkers: "",
		colActiveWorkers:       int64(0),
		colQueueDepth:          "",
		colRequests24h:         "",
	}
	got := make(map[string]any, len(rows))
	for _, row := range rows {
		got[row[0].(string)] = row[1]
	}
	if len(got) != len(want) {
		t.Fatalf("row count %d, want %d: %v", len(got), len(want), got)
	}
	for field, value := range want {
		if got[field] != value {
			t.Errorf("%s: got %#v, want %#v", field, got[field], value)
		}
	}
}

func TestAppResult_RedactsEnvironmentVariableValues(t *testing.T) {
	r := appResult{
		AppId: testAppID,
		EnvironmentVariables: []serverlessapi.EnvironmentVariable{
			{
				Key:   testEnvKey,
				Value: testEnvValue,
			},
		},
	}

	js, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	if strings.Contains(string(js), testEnvValue) || !strings.Contains(string(js), redactedEnvValue) {
		t.Fatalf("json = %s", js)
	}
	if !strings.Contains(string(js), testEnvKey) {
		t.Fatalf("json dropped the variable name: %s", js)
	}

	var yamlOut bytes.Buffer
	if err := output.PrintTo(&yamlOut, output.FormatYAML, r); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	ym := yamlOut.Bytes()
	if strings.Contains(string(ym), testEnvValue) || !strings.Contains(string(ym), redactedEnvValue) {
		t.Fatalf("yaml = %s", ym)
	}
	if !strings.Contains(string(ym), testEnvKey) {
		t.Fatalf("yaml dropped the variable name: %s", ym)
	}

	if r.EnvironmentVariables[0].Value != testEnvValue {
		t.Fatalf("redaction mutated the app: %q", r.EnvironmentVariables[0].Value)
	}
}

// The errOut buffer is not an *os.File, so the stdout write is unconditional
// and the hint is still copied into the buffer.
func TestPrintPage_TableWritesNextCursorToErrOut(t *testing.T) {
	next := "page-2"
	page := serverlessapi.Page[serverlessapi.App]{
		Data:       nil,
		NextCursor: &next,
	}

	var errOut bytes.Buffer
	if err := printPage(output.FormatTable, page, appsResult(page.Data), &errOut, ""); err != nil {
		t.Fatalf("printPage: %v", err)
	}
	if !strings.Contains(errOut.String(), "--cursor page-2") {
		t.Fatalf("errOut missing next-page hint: %q", errOut.String())
	}
}

// The errOut buffer is not an *os.File, so the stdout write is unconditional
// and the hint, including the extra flags, is still copied into the buffer.
func TestPrintPage_TableIncludesExtraCursorFlags(t *testing.T) {
	next := "page-2"
	page := serverlessapi.Page[serverlessapi.SecretAttachment]{
		Data:       nil,
		NextCursor: &next,
	}

	var errOut bytes.Buffer
	if err := printPage(output.FormatTable, page, secretAttachmentsResult(page.Data), &errOut, "--status ready"); err != nil {
		t.Fatalf("printPage: %v", err)
	}
	if !strings.Contains(errOut.String(), "--status ready --cursor page-2") {
		t.Fatalf("errOut missing extra flags in next-page hint: %q", errOut.String())
	}
}

// TestWriteNextPageHint_SameFileOnce checks the hint is written once when the
// two writers are descriptors of one file, and once to each when they are not.
// O_APPEND makes a second write visible; independent offsets would overwrite.
func TestWriteNextPageHint_SameFileOnce(t *testing.T) {
	next := "page-2"
	want := "\nNext page: --cursor page-2\n"

	t.Run("same file", func(t *testing.T) {
		path := createTemp(t)
		stdout := openAppend(t, path)
		errOut := openAppend(t, path)
		if err := writeNextPageHint(stdout, errOut, &next, ""); err != nil {
			t.Fatal(err)
		}
		if got := readTemp(t, path); got != want {
			t.Fatalf("hint = %q, want one copy %q", got, want)
		}
	})

	t.Run("different files", func(t *testing.T) {
		outPath := createTemp(t)
		errPath := createTemp(t)
		stdout := openAppend(t, outPath)
		errOut := openAppend(t, errPath)
		if err := writeNextPageHint(stdout, errOut, &next, ""); err != nil {
			t.Fatal(err)
		}
		if got := readTemp(t, outPath); got != want {
			t.Fatalf("stdout hint = %q, want %q", got, want)
		}
		if got := readTemp(t, errPath); got != want {
			t.Fatalf("errOut hint = %q, want %q", got, want)
		}
	})

	t.Run("same writer", func(t *testing.T) {
		path := createTemp(t)
		stdout := openAppend(t, path)
		if err := writeNextPageHint(stdout, stdout, &next, ""); err != nil {
			t.Fatal(err)
		}
		if got := readTemp(t, path); got != want {
			t.Fatalf("hint = %q, want one copy %q", got, want)
		}
	})

	t.Run("buffer", func(t *testing.T) {
		path := createTemp(t)
		stdout := openAppend(t, path)
		var errOut bytes.Buffer
		if err := writeNextPageHint(stdout, &errOut, &next, ""); err != nil {
			t.Fatal(err)
		}
		if errOut.String() != want {
			t.Fatalf("buffer = %q, want %q", errOut.String(), want)
		}
	})

	t.Run("stat error", func(t *testing.T) {
		closed, err := os.CreateTemp(t.TempDir(), "closed")
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		if !sameWriter(closed, closed) {
			t.Fatal("Stat error did not fall back to pointer equality")
		}
		stdout := openAppend(t, createTemp(t))
		if sameWriter(stdout, closed) {
			t.Fatal("a closed file compared equal to a different file")
		}
		if err := writeNextPageHint(stdout, closed, &next, ""); err == nil {
			t.Fatal("expected the closed errOut write to fail")
		}
	})
}

func createTemp(t *testing.T) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "hint")
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

func openAppend(t *testing.T, name string) *os.File {
	t.Helper()
	f, err := os.OpenFile(name, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func readTemp(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSecretsResult_NoValueColumn(t *testing.T) {
	tables := []output.Tabular{
		secretsResult{},
		secretAttachmentsResult{},
		secretResult{},
		secretRemovedResult{Name: testSecretName},
		secretAttachResult{AppID: testAppID, Name: testSecretName, EnvVarName: "BAR"},
		secretDetachResult{AppID: testAppID, Name: testSecretName},
	}
	for _, table := range tables {
		headers := table.Headers()
		for _, h := range headers {
			if strings.EqualFold(h, "value") {
				t.Fatalf("%T table must not include a Value column: %v", table, headers)
			}
		}
	}
}

func TestEnvVarsResult_ShowsValue(t *testing.T) {
	created := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	ev := serverlessapi.EnvironmentVariable{
		Key:       testEnvKey,
		Value:     testEnvValue,
		CreatedAt: &created,
		UpdatedAt: &created,
	}

	tables := []output.Tabular{
		envVarsResult{ev},
		envVarResult(ev),
	}
	for _, table := range tables {
		hasValue := slices.Contains(table.Headers(), colValue)
		if !hasValue {
			t.Fatalf("%T table must include a Value column: %v", table, table.Headers())
		}
		rows := table.Rows()
		if len(rows) != 1 {
			t.Fatalf("%T: expected 1 row, got %d", table, len(rows))
		}
		if rows[0][0] != testEnvKey || rows[0][1] != testEnvValue {
			t.Fatalf("%T: unexpected row %#v", table, rows[0])
		}
	}

	unset := envUnsetResult{AppID: testAppID, Key: testEnvKey}
	for _, h := range unset.Headers() {
		if strings.EqualFold(h, "value") {
			t.Fatalf("envUnsetResult must not include a Value column: %v", unset.Headers())
		}
	}
	rows := unset.Rows()
	if len(rows) != 1 || rows[0][0] != testAppID || rows[0][1] != testEnvKey {
		t.Fatalf("envUnsetResult: unexpected row %#v", rows)
	}
}

func TestVersionsResult_NilBuildID(t *testing.T) {
	rows := (versionsResult{{
		Id:            uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		VersionNumber: 1,
		CreatedAt:     time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC),
	}}).Rows()
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	if rows[0][2] != "" {
		t.Fatalf("nil BuildId should render empty, got %#v", rows[0][2])
	}
}

func TestVersionResult_NilBuildID(t *testing.T) {
	rows := (versionResult{
		Id:            uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		AppId:         testAppID,
		VersionNumber: 1,
		CreatedAt:     time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC),
	}).Rows()
	if len(rows) != 5 {
		t.Fatalf("expected 5 rows, got %d", len(rows))
	}
	if rows[3][1] != "" {
		t.Fatalf("nil BuildId should render empty, got %#v", rows[3][1])
	}
	if rows[4][0] != colCreated {
		t.Fatalf("omitted mounts should print no row, got %#v", rows[4])
	}
	if rows[0][1] != int32(1) {
		t.Fatalf("version number: got %#v", rows[0][1])
	}
	if rows[2][1] != testAppID {
		t.Fatalf("appId: got %#v", rows[2][1])
	}
}

func TestVersionDeletedResult(t *testing.T) {
	r := versionDeletedResult{AppID: testAppID, VersionNumber: 2}
	if got := r.Headers(); len(got) != 2 || got[0] != colApp || got[1] != colVersion {
		t.Fatalf("headers: %v", got)
	}
	rows := r.Rows()
	if len(rows) != 1 || rows[0][0] != testAppID || rows[0][1] != int32(2) {
		t.Fatalf("unexpected row %#v", rows)
	}
}

func TestParseVersionNumber(t *testing.T) {
	got, err := parseVersionNumber("1")
	if err != nil || got != 1 {
		t.Fatalf("1: got=%d err=%v", got, err)
	}

	for _, in := range []string{"foo", "1.5", "0", "-1"} {
		_, err = parseVersionNumber(in)
		if err == nil {
			t.Fatalf("expected error for %q", in)
		}
		if !strings.Contains(err.Error(), "invalid versionNumber") {
			t.Fatalf("%q: error %q should mention invalid versionNumber", in, err)
		}
	}
}

func TestBuildsResult_OmitsLogTailColumn(t *testing.T) {
	tables := []output.Tabular{
		buildsResult{},
		buildResult{},
	}
	for _, table := range tables {
		for _, h := range table.Headers() {
			if strings.Contains(strings.ToLower(h), "log") {
				t.Fatalf("%T table must not include a log column: %v", table, table.Headers())
			}
		}
	}
}

func TestBuildResult_NilOptionalFields(t *testing.T) {
	rows := (buildResult{
		Id:     uuid.MustParse("33333333-3333-3333-3333-333333333333"),
		Status: "queued",
	}).Rows()
	if len(rows) != 5 {
		t.Fatalf("expected 5 rows, got %d", len(rows))
	}
	if rows[2][1] != "" {
		t.Fatalf("nil Error should render empty, got %#v", rows[2][1])
	}
	if rows[3][1] != "" {
		t.Fatalf("nil ExitCode should render empty, got %#v", rows[3][1])
	}
}

func TestBuildDeletedResult(t *testing.T) {
	id := "33333333-3333-3333-3333-333333333333"
	r := buildDeletedResult{AppID: testAppID, BuildID: id}
	if got := r.Headers(); len(got) != 2 || got[0] != colApp || got[1] != colID {
		t.Fatalf("headers: %v", got)
	}
	rows := r.Rows()
	if len(rows) != 1 || rows[0][0] != testAppID || rows[0][1] != id {
		t.Fatalf("unexpected row %#v", rows)
	}
}

func TestWorkersResult_NilNodeName(t *testing.T) {
	rows := (workersResult{{
		Id:      uuid.MustParse("44444444-4444-4444-4444-444444444444"),
		Status:  "ready",
		PodName: "worker-0",
	}}).Rows()
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	if rows[0][4] != "" {
		t.Fatalf("nil NodeName should render empty, got %#v", rows[0][4])
	}
}

func TestEndpointResult(t *testing.T) {
	created := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	rows := (endpointResult{
		Id:        uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		AppId:     testAppID,
		Path:      testEndpointPath,
		CreatedAt: &created,
	}).Rows()
	if len(rows) != 9 {
		t.Fatalf("expected 9 rows, got %d", len(rows))
	}
	if rows[0][1] != "generate" || rows[2][1] != testAppID {
		t.Fatalf("unexpected rows %#v", rows)
	}
	if rows[4][1] != "" {
		t.Fatalf("nil UpdatedAt should render empty, got %#v", rows[4][1])
	}
	got := make(map[string]any, len(rows))
	for _, row := range rows {
		got[row[0].(string)] = row[1]
	}
	if v, ok := got[colStatus]; !ok || v != "" {
		t.Fatalf("nil runtime status should render empty, got %#v", v)
	}
}

func TestWorkerResult_NilOptionalFields(t *testing.T) {
	created := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	rows := (workerResult{
		Id:               uuid.MustParse("44444444-4444-4444-4444-444444444444"),
		AppId:            testAppID,
		Status:           "ready",
		PodName:          "worker-0",
		GpuCount:         1,
		VersionId:        uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		CreatedAt:        created,
		StatusOccurredAt: created,
	}).Rows()
	if len(rows) != 12 {
		t.Fatalf("expected 12 rows, got %d", len(rows))
	}
	if rows[4][1] != "" {
		t.Fatalf("nil NodeName should render empty, got %#v", rows[4][1])
	}
	if rows[5][1] != "" {
		t.Fatalf("nil GpuType should render empty, got %#v", rows[5][1])
	}
	if rows[8][0] != "Last seen" || rows[8][1] != "" {
		t.Fatalf("no mounts should print no row before an empty Last seen, got %#v", rows[8])
	}
	if rows[11][1] != "" {
		t.Fatalf("nil StatusReason should render empty, got %#v", rows[11][1])
	}
}

// appRegionsCase is one app response for TestAppResultKeepsOmittedRegionsOmitted.
type appRegionsCase struct {
	name string
	// regions is the regions member appended to the app's JSON, or empty to
	// omit it.
	regions string
	// want is what the output holds exactly when regions is sent.
	want string
}

// An API that does not send an app's regions yet must not print them as null in
// JSON and YAML; one that sends them keeps them.
func TestAppResultKeepsOmittedRegionsOmitted(t *testing.T) {
	for _, tc := range []appRegionsCase{
		{
			name:    "omitted",
			regions: ``,
			want:    `"regions"`,
		},
		{
			name:    "sent",
			regions: `,"regions":["global"]`,
			want:    `"regions":["global"]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var app serverlessapi.App
			if err := json.Unmarshal([]byte(`{"appId":"`+testAppID+`"`+tc.regions+`}`), &app); err != nil {
				t.Fatalf("decode: %v", err)
			}
			out, err := json.Marshal(appResult(app))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got, sent := strings.Contains(string(out), tc.want), tc.regions != ""; got != sent {
				t.Fatalf("output = %s, want %s printed: %v", out, tc.want, sent)
			}
		})
	}
}

// An API that does not send servingWorkers yet must not print a zero count in
// JSON and YAML; one that sends zero keeps it.
func TestAppResultKeepsAnOmittedServingWorkersOmitted(t *testing.T) {
	for _, tc := range []struct {
		name, runtime string
		want          bool
	}{
		{"omitted", `{"activeWorkers":2,"provisionedGpuCount":2,"calculatedAt":"2026-07-30T12:00:00Z"}`, false},
		{"zero", `{"activeWorkers":2,"servingWorkers":0,"provisionedGpuCount":2,"calculatedAt":"2026-07-30T12:00:00Z"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var app serverlessapi.App
			if err := json.Unmarshal([]byte(`{"appId":"`+testAppID+`","runtime":`+tc.runtime+`}`), &app); err != nil {
				t.Fatalf("decode: %v", err)
			}
			out, err := json.Marshal(appResult(app))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got := strings.Contains(string(out), `"servingWorkers":0`); got != tc.want {
				t.Fatalf("output = %s, want servingWorkers printed: %v", out, tc.want)
			}
		})
	}
}

type mountsColumnCase struct {
	name  string
	table output.Tabular
	want  bool
}

// A list prints a mounts column only when an item has mounts, so an
// organization without Shared Volumes never sees one, and an item without
// mounts in a list that has the column prints noValue.
func TestListsPrintAMountsColumnOnlyWithMounts(t *testing.T) {
	versionMounts := &[]serverlessapi.VolumeMount{{Name: "model-weights", MountPath: "/models"}}
	workerMounts := &[]serverlessapi.VolumeWorkerMount{{Name: "model-weights", MountPath: "/models"}}
	for _, tc := range []mountsColumnCase{
		{"versions without mounts", versionsResult{{VersionNumber: 1}, {VersionNumber: 2}}, false},
		{"versions with mounts", versionsResult{{VersionNumber: 1}, {VersionNumber: 2, Mounts: versionMounts}}, true},
		{"workers without mounts", workersResult{{PodName: "a"}, {PodName: "b"}}, false},
		{"workers with mounts", workersResult{{PodName: "a"}, {PodName: "b", Mounts: workerMounts}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := tc.table.Headers()
			col := slices.Index(headers, colMounts)
			if got := col >= 0; got != tc.want {
				t.Fatalf("headers = %v, want a %s column: %v", headers, colMounts, tc.want)
			}
			rows := tc.table.Rows()
			for _, row := range rows {
				if len(row) != len(headers) {
					t.Fatalf("row %v has %d cells, want %d", row, len(row), len(headers))
				}
			}
			if tc.want && rows[0][col] != noValue {
				t.Fatalf("item without mounts = %#v, want %q", rows[0][col], noValue)
			}
		})
	}
}
