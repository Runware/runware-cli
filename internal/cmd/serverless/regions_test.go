package serverless

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
)

const regionFlag = "--region"

func TestDeployRegionCreateAndRead(t *testing.T) {
	for _, region := range []string{"na", globalRegion, ""} {
		t.Run("region="+region, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, map[string]string{testModelFile: testPySource})
			stored := ""
			uploads := newSourceUploadStub(t)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/environments/"):
					_, _ = io.WriteString(w, `{"name":"production"}`)
					return
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, regionAppBody(stored))
			}))
			defer api.Close()
			t.Setenv("RUNWARE_API_KEY", "test-key")
			t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)
			args := []string{testDeployCommand, testModelFile, testSrcDirFlag, dir, testIDFlag, testAppID, testGPUTypeFlag, testGPUType}
			if region != "" {
				args = append(args, regionFlag, region)
			}
			if _, err := runRegionCommand(t, args...); err != nil {
				t.Fatal(err)
			}
			out, err := runRegionCommand(t, testAppsGroup, testShowCmd, testAppID, "--format", formatJSON)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, `"`+stored+`"`) {
				t.Fatalf("show = %s, want region %s", out, stored)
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
	cmd.SetArgs([]string{"pin-region", testAppID, "eu", testEnvFlag, "staging"})
	out, err := captureStdout(t, cmd.Execute)
	if err != nil {
		t.Fatal(err)
	}
	if patches != 1 || !strings.Contains(out, "eu") {
		t.Fatalf("patches=%d output=%s", patches, out)
	}
}

func TestRegionRejections(t *testing.T) {
	for _, args := range [][]string{
		{testDeployCommand, regionFlag, ""},
		{testDeployCommand, regionFlag, "na,eu"},
		{testAppsGroup, "pin-region", testAppID, globalRegion},
		{testAppsGroup, "pin-region", testAppID, "EU"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if _, err := runRegionCommand(t, args...); err == nil {
				t.Fatal("invalid region accepted")
			}
		})
	}
}

func TestRegionProblemDetails(t *testing.T) {
	const detail = `GPU type h100 has no pool in region eu`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"title":"Unprocessable Entity","status":422,"detail":"`+detail+`","errors":[{"pointer":"/regions/0","detail":"region eu is not allowed"}]}`)
	}))
	defer api.Close()
	t.Setenv("RUNWARE_API_KEY", "test-key")
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)
	_, err := runRegionCommand(t, testAppsGroup, "pin-region", testAppID, "eu")
	if err == nil || !strings.Contains(err.Error(), detail) || !strings.Contains(err.Error(), "/regions/0: region eu is not allowed") {
		t.Fatalf("error = %v", err)
	}
}

func TestRegionsAndAppDisplay(t *testing.T) {
	for _, format := range []string{testTableFormat, formatJSON, formatYAML} {
		t.Run(format, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			}))
			defer api.Close()
			t.Setenv("RUNWARE_API_KEY", "test-key")
			t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)
			for _, args := range [][]string{{"regions", testListCmd}, {testAppsGroup, testListCmd}, {testAppsGroup, testShowCmd, testAppID}} {
				out, err := runRegionCommand(t, append(args, "--format", format)...)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, "eu") {
					t.Fatalf("output = %s", out)
				}
				if args[0] == "regions" && !strings.Contains(out, "Europe") {
					t.Fatalf("regions = %s", out)
				}
				if args[0] == testAppsGroup && format == testTableFormat && !strings.Contains(strings.ToLower(out), "region") {
					t.Fatalf("app = %s", out)
				}
			}
		})
	}
}

func regionAppBody(region string) string {
	return strings.TrimSuffix(strings.TrimSpace(activeAppBody("")), "}") + `,"regions":["` + region + `"]}`
}

func runRegionCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewCmd(log.New(io.Discard))
	cmd.PersistentFlags().String("format", testTableFormat, "")
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return captureStdout(t, cmd.Execute)
}
