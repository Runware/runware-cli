package serverless

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	"github.com/runware/runware-cli/internal/output"
)

const regionFlag = "--region"

func TestDeployRegionCreateAndRead(t *testing.T) {
	for _, region := range []string{"na", globalRegion, ""} {
		t.Run("region="+region, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{testModelFile: testPySource})
			stored := ""
			uploads := newSourceUploadStub(t)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if uploads(w, r) {
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == testAppsPath+"/"+testAppID:
					if stored == "" {
						w.Header().Set("Content-Type", "application/problem+json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, `{"title":"Not Found","status":404}`)
						return
					}
				case r.Method == http.MethodPost && r.URL.Path == testAppsPath:
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					raw, sent := body["regions"]
					if region == "" && sent {
						t.Errorf("default regions sent: %s", raw)
					}
					if region != "" && string(raw) != `["`+region+`"]` {
						t.Errorf("regions = %s", raw)
					}
					stored = region
					if stored == "" {
						stored = globalRegion
					}
					w.WriteHeader(http.StatusCreated)
				case r.Method == http.MethodGet && r.URL.Path == "/v1/regions":
					_, _ = io.WriteString(w, regionsListBody)
					return
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/environments/"):
					_, _ = io.WriteString(w, `{"name":"production"}`)
					return
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, regionAppBody(stored))
			})
			args := []string{testDeployCommand, testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID, testGPUTypeFlag, testGPUType}
			if region != "" {
				args = append(args, regionFlag, region)
			}
			if r := runServerlessFormatted(t, handler, nil, output.FormatJSON, args...); r.err != nil {
				t.Fatal(r.err)
			}
			r := runServerlessFormatted(t, handler, nil, output.FormatJSON, testAppsGroup, testShowCmd, testAppID)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if !strings.Contains(r.stdout, `"`+stored+`"`) {
				t.Fatalf("show = %s, want region %s", r.stdout, stored)
			}
		})
	}
}

func TestDeployRegionPreservesExistingApp(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{testModelFile: testPySource})
	for _, region := range []string{"", "na", "eu", globalRegion} {
		t.Run("region="+region, func(t *testing.T) {
			args := []string{testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID}
			if region != "" {
				args = append(args, regionFlag, region)
			}
			updates, creates, err := runDeployAgainstExistingApp(t, regionAppBody("na"), args...)
			if region == "" || region == "na" {
				if err != nil || updates != 1 || creates != 0 {
					t.Fatalf("updates=%d creates=%d err=%v", updates, creates, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "apps pin-region") || updates != 0 || creates != 0 {
				t.Fatalf("updates=%d creates=%d err=%v", updates, creates, err)
			}
		})
	}
}

// An app read without regions predates them and runs global.
func TestDeployRegionExistingAppWithoutRegions(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{testModelFile: testPySource})
	for _, region := range []string{globalRegion, "na"} {
		t.Run("region="+region, func(t *testing.T) {
			updates, creates, err := runDeployAgainstExistingApp(t, activeAppBody(""), testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID, regionFlag, region)
			if region == globalRegion {
				if err != nil || updates != 1 || creates != 0 {
					t.Fatalf("updates=%d creates=%d err=%v", updates, creates, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "apps pin-region") || updates != 0 || creates != 0 {
				t.Fatalf("updates=%d creates=%d err=%v", updates, creates, err)
			}
		})
	}
}

// A region missing from the organization's list fails before the upload; a
// list that cannot be read leaves the decision to the server.
func TestDeployRegionCheckedBeforeUpload(t *testing.T) {
	for _, listStatus := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(http.StatusText(listStatus), func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{testModelFile: testPySource})
			var creates int
			uploads := newSourceUploadStub(t)
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if uploads(w, r) {
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == testAppsPath+"/"+testAppID:
					w.Header().Set("Content-Type", "application/problem+json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"title":"Not Found","status":404}`)
				case r.Method == http.MethodGet && r.URL.Path == "/v1/regions":
					w.WriteHeader(listStatus)
					if listStatus == http.StatusOK {
						_, _ = io.WriteString(w, regionsListBody)
					} else {
						_, _ = io.WriteString(w, `{"title":"Internal Server Error","status":500}`)
					}
				case r.Method == http.MethodPost && r.URL.Path == testAppsPath:
					creates++
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, regionAppBody("us"))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			r := runServerlessFormatted(t, handler, nil, output.FormatJSON, testDeployCommand, testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID, testGPUTypeFlag, testGPUType, regionFlag, "us")
			if listStatus == http.StatusOK {
				if r.err == nil || !strings.Contains(r.err.Error(), "regions list") || creates != 0 {
					t.Fatalf("creates=%d err=%v", creates, r.err)
				}
				for _, req := range r.requests {
					if req.method != http.MethodGet {
						t.Fatalf("request after refusal: %s %s", req.method, req.path)
					}
				}
			} else if r.err != nil || creates != 1 {
				t.Fatalf("creates=%d err=%v", creates, r.err)
			}
		})
	}
}

func TestPinRegionWarnsBeforePatch(t *testing.T) {
	var stderr bytes.Buffer
	var patches int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(stderr.String(), "permanent") {
			t.Error("warning missing before request")
		}
		if r.Method != http.MethodPatch || r.URL.Path != testAppsPath+"/"+testAppID || r.URL.Query().Get("environment") != "staging" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body) != 1 || string(body["regions"]) != `["eu"]` {
			t.Errorf("patch = %v", body)
		}
		patches++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, regionAppBody("eu"))
	}))
	defer api.Close()
	t.Setenv("RUNWARE_API_KEY", "test-key")
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)
	cmd := newAppsCmd(log.New(io.Discard))
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"pin-region", testAppID, "eu", testEnvFlag, "staging", "--yes"})
	out, err := captureStdout(t, cmd.Execute)
	if err != nil {
		t.Fatal(err)
	}
	if patches != 1 || !strings.Contains(out, "eu") {
		t.Fatalf("patches=%d output=%s", patches, out)
	}
}

func TestPinRegionConfirms(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, regionAppBody("eu"))
	})
	for _, tc := range []struct {
		name    string
		stdin   io.Reader
		wantErr error
	}{
		{"no terminal", strings.NewReader("y\n"), errPinNeedsConfirm},
		{"declined", terminalInput{strings.NewReader("n\n")}, errPinDeclined},
		{"accepted", terminalInput{strings.NewReader("y\n")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runServerlessWith(t, handler, tc.stdin, testAppsGroup, "pin-region", testAppID, "eu")
			if !errors.Is(r.err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", r.err, tc.wantErr)
			}
			if sent := len(r.requests) > 0; sent != (tc.wantErr == nil) {
				t.Fatalf("requests = %v", r.requests)
			}
		})
	}
}

func TestRegionRejections(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{testModelFile: testPySource})
	for _, value := range []string{"", "na,eu", "EU", strings.Repeat("a", 33)} {
		args := []string{testDeployCommand, testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID, testGPUTypeFlag, testGPUType, regionFlag, value}
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
		r := runServerlessFormatted(t, handler, nil, output.FormatJSON, args...)
		if r.err == nil || !strings.Contains(r.err.Error(), "region must be a code") || len(r.requests) != 0 {
			t.Fatalf("region %q: error=%v requests=%v", value, r.err, r.requests)
		}
	}
	r := runServerlessFormatted(t, nil, nil, output.FormatJSON, testAppsGroup, "pin-region", testAppID, globalRegion)
	if r.err == nil || !strings.Contains(r.err.Error(), "pinning cannot be undone") || len(r.requests) != 0 {
		t.Fatalf("global pin: error=%v requests=%v", r.err, r.requests)
	}
}

func TestRegionSyntaxMatchesSpec(t *testing.T) {
	schema := regexp.MustCompile(loadOpenAPISpec(t).Components.Schemas["RegionCode"].Pattern)
	values := []string{"a", "a1-b", strings.Repeat("a", 32), "", strings.Repeat("a", 33), "1a", "-a", "na,eu", "EU", "a_", "a\n"}
	for _, value := range values {
		if got, want := validateRegion(value) == nil, schema.MatchString(value); got != want {
			t.Errorf("region %q accepted=%v, spec=%v", value, got, want)
		}
	}
}

func TestRegionProblemDetails(t *testing.T) {
	const detail = `GPU type h100 has no pool in region eu`
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"title":"Unprocessable Entity","status":422,"detail":"`+detail+`","errors":[{"pointer":"/regions/0","detail":"region eu is not allowed"}]}`)
	})
	r := runServerlessFormatted(t, handler, nil, output.FormatJSON, testAppsGroup, "pin-region", testAppID, "eu", "--yes")
	if r.err == nil || !strings.Contains(r.err.Error(), detail) || !strings.Contains(r.err.Error(), "/regions/0: region eu is not allowed") {
		t.Fatalf("error = %v", r.err)
	}
}

func TestRegionsListErrors(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"title":"Refused","detail":"region list unavailable"}`)
		})
		r := runServerlessFormatted(t, handler, nil, output.FormatJSON, "regions", testListCmd)
		if r.err == nil || !strings.Contains(r.err.Error(), "region list unavailable") {
			t.Fatalf("status %d: error=%v", status, r.err)
		}
	}
}

func TestRegionsAndAppDisplay(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/regions":
			if r.Header.Get("Authorization") != "Bearer test-key" {
				t.Error("missing authentication")
			}
			_, _ = io.WriteString(w, `{"data":[{"code":"global","name":"Global"},{"code":"eu","name":"Europe"}]}`)
		case testAppsPath:
			_, _ = io.WriteString(w, `{"data":[`+regionAppBody("eu")+`]}`)
		case testAppsPath + "/" + testAppID:
			_, _ = io.WriteString(w, regionAppBody("eu"))
		case testAppsPath + "/" + testAppID + "/workers":
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	// Key on the row label: the show table also prints "Queue depth", which
	// contains "eu".
	show := appResult{AppId: testAppID, Regions: new([]string{"eu"})}.Rows()
	if i := slices.IndexFunc(show, func(row []any) bool { return row[0] == colRegion }); i < 0 || show[i][1] != "eu" {
		t.Fatalf("show rows = %v, want Region eu", show)
	}
	for _, format := range []output.Format{output.FormatTable, output.FormatJSON, output.FormatYAML} {
		for _, args := range [][]string{{"regions", testListCmd}, {testAppsGroup, testListCmd}, {testAppsGroup, testShowCmd, testAppID}} {
			r := runServerlessFormatted(t, handler, nil, format, args...)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if !strings.Contains(r.stdout, "eu") {
				t.Fatalf("output=%s", r.stdout)
			}
			if args[0] == "regions" && !strings.Contains(r.stdout, "Europe") {
				t.Fatalf("regions=%s", r.stdout)
			}
		}
	}
}

func TestRegionTableCells(t *testing.T) {
	regions := regionsResult{
		{
			Code: globalRegion,
			Name: "Global",
		},
		{
			Code: "eu",
			Name: "Europe",
		},
	}
	if !reflect.DeepEqual(regions.Headers(), []string{colCode, colName}) || !reflect.DeepEqual(regions.Rows(), [][]any{{globalRegion, "Global"}, {"eu", "Europe"}}) {
		t.Fatalf("regions table: %v %v", regions.Headers(), regions.Rows())
	}
	apps := appsResult{
		{
			AppId:   "app-global",
			Regions: new([]string{globalRegion}),
		},
		{
			AppId:   "app-na",
			Regions: new([]string{"na"}),
		},
		{
			AppId:   "app-empty",
			Regions: new([]string{}),
		},
		{AppId: "app-omitted"},
	}
	want := []string{globalRegion, "na", noValue, noValue}
	for i, row := range apps.Rows() {
		cells := map[string]any{}
		for j, header := range apps.Headers() {
			cells[header] = row[j]
		}
		if cells[colID] != apps[i].AppId || cells[colRegion] != want[i] {
			t.Errorf("app row=%v, want region=%s", cells, want[i])
		}
	}
}

const regionsListBody = `{"data":[{"code":"global","name":"Global"},{"code":"na","name":"North America"},{"code":"eu","name":"Europe"}]}`

func regionAppBody(region string) string {
	return strings.TrimSuffix(strings.TrimSpace(activeAppBody("")), "}") + `,"regions":["` + region + `"]}`
}
