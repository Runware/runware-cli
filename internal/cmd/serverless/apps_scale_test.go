package serverless

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestWorkerConfigPatchFromFlags_EachFlag(t *testing.T) {
	cases := []struct {
		args []string
		key  string
		want any
	}{
		{[]string{"--max-workers", "2"}, "maxWorkers", float64(2)},
		{[]string{testMinWorkersFlag, "0"}, "minWorkers", float64(0)},
		{[]string{testIdleTTLFlag, "120"}, "idleTtlSecs", float64(120)},
		{[]string{testScalingDelayFlag, "15"}, "scalingDelaySecs", float64(15)},
		{[]string{testGPUTypeFlag, testGPUType}, "gpuType", testGPUType},
		{[]string{testGPUsPerWorkerFlag, "2"}, "gpusPerWorker", float64(2)},
		{[]string{testFallbackGPUTypeFlag, testGPUType}, "fallbackGpuType", testGPUType},
		{[]string{testMinAvailableWorkersFlag, "1"}, "minAvailableWorkers", float64(1)},
		{[]string{testAvailableWorkersPctFlag, "50"}, "availableWorkersPct", float64(50)},
		{[]string{testShmSizeFlag, "4096"}, "shmSizeMib", float64(4096)},
		{[]string{testWorkerConcurrencyFlag, "8"}, "concurrency", float64(8)},
	}

	registered, _ := newScaleFlagCmd()
	tested := make(map[string]struct{}, len(cases))
	for _, tc := range cases {
		name := strings.TrimPrefix(tc.args[0], "--")
		tested[name] = struct{}{}

		cmd, flags := newScaleFlagCmd()
		if err := cmd.ParseFlags(tc.args); err != nil {
			t.Fatalf("%s: ParseFlags: %v", name, err)
		}

		patch, err := workerConfigPatchFromFlags(cmd, *flags)
		if err != nil {
			t.Fatalf("%s: workerConfigPatchFromFlags: %v", name, err)
		}

		raw, err := json.Marshal(patch)
		if err != nil {
			t.Fatalf("%s: marshal patch: %v", name, err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: unmarshal patch: %v", name, err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: omitted flags should not appear, got %s", name, raw)
		}
		if got[tc.key] != tc.want {
			t.Fatalf("%s: JSON %s=%v, want %v (%s)", name, tc.key, got[tc.key], tc.want, raw)
		}

		wrap, err := json.Marshal(serverlessapi.AppUpdate{Configuration: patch})
		if err != nil {
			t.Fatalf("%s: marshal update: %v", name, err)
		}
		var outer map[string]json.RawMessage
		if err := json.Unmarshal(wrap, &outer); err != nil {
			t.Fatalf("%s: unmarshal update: %v", name, err)
		}
		if len(outer) != 1 {
			t.Fatalf("%s: update body should only include configuration, got %s", name, wrap)
		}
		if _, ok := outer["configuration"]; !ok {
			t.Fatalf("%s: missing configuration: %s", name, wrap)
		}
	}

	registered.LocalFlags().VisitAll(func(f *pflag.Flag) {
		if _, ok := tested[f.Name]; !ok {
			t.Errorf("flag %q is registered but has no patch test", f.Name)
		}
	})
	for name := range tested {
		if registered.LocalFlags().Lookup(name) == nil {
			t.Errorf("patch test has %q but bindScaleFlags did not register it", name)
		}
	}
}

func TestWorkerConfigPatchFromFlags_RejectsGPUsPerWorker(t *testing.T) {
	cmd, flags := newScaleFlagCmd()
	if err := cmd.ParseFlags([]string{testGPUsPerWorkerFlag, "3"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := workerConfigPatchFromFlags(cmd, *flags)
	if err == nil || !strings.Contains(err.Error(), gpusPerWorkerValuesText()) {
		t.Fatalf("workerConfigPatchFromFlags = %v, want an allowed-values error", err)
	}
}

// Only the minimum is checked here: the API's 422 names the maximum, and a copy of it
// would keep a raised one out of reach until the CLI is upgraded.
func TestWorkerConfigPatchFromFlags_RejectsConcurrency(t *testing.T) {
	for value, ok := range map[string]bool{"0": false, "-1": false, "1": true, "65": true, "4096": true} {
		cmd, flags := newScaleFlagCmd()
		if err := cmd.ParseFlags([]string{testWorkerConcurrencyFlag, value}); err != nil {
			t.Fatalf("ParseFlags: %v", err)
		}
		_, err := workerConfigPatchFromFlags(cmd, *flags)
		if ok && err != nil {
			t.Errorf("%s: workerConfigPatchFromFlags = %v, want accepted", value, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "--concurrency must be at least 1")) {
			t.Errorf("%s: workerConfigPatchFromFlags = %v, want the minimum", value, err)
		}
	}
}

// TestAppsScale_SendsConcurrencyOnlyWhenSet checks the request apps scale sends:
// --concurrency 8 puts 8 in the PATCH, and another scale flag alone leaves the
// field out, so the app keeps its stored value.
func TestAppsScale_SendsConcurrencyOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want any
	}{
		{args: []string{testWorkerConcurrencyFlag, "8"}, want: float64(8)},
		{args: []string{testMaxWorkersFlag, "3"}, want: nil},
	} {
		var sent map[string]any
		run := runServerlessAgainst(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch || r.URL.Path != testAppsPath+"/"+testAppID {
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body struct {
				Configuration map[string]any `json:"configuration"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode: %v", err)
			}
			sent = body.Configuration
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, activeAppBody(""))
		}, append([]string{testAppsGroup, "scale", testAppID}, tc.args...)...)
		if run.err != nil {
			t.Fatalf("%v: %v", tc.args, run.err)
		}
		got, present := sent["concurrency"]
		if tc.want == nil && present {
			t.Errorf("%v: sent concurrency %v, want it left out", tc.args, got)
		}
		if tc.want != nil && got != tc.want {
			t.Errorf("%v: sent concurrency %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestWorkerConfigPatchFromFlags_RequiresAFlag(t *testing.T) {
	cmd, flags := newScaleFlagCmd()
	if err := cmd.ParseFlags([]string{}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	_, err := workerConfigPatchFromFlags(cmd, *flags)
	if err == nil {
		t.Fatal("expected error when no scaling flags are set")
	}
	if !strings.Contains(err.Error(), "at least one scaling flag") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func newScaleFlagCmd() (*cobra.Command, *scaleFlags) {
	cmd := &cobra.Command{Use: "scale"}
	flags := &scaleFlags{}
	bindScaleFlags(cmd, flags)
	return cmd, flags
}

// The API names the /dev/shm limit of the worker in its 422, and that limit is
// the only way a person learns how high --shm-size may go.
func TestAppsScale_ShowsTheShmSizeLimit(t *testing.T) {
	const limit = "must be at most 49152, the memory in MiB of a l40s worker with 1 GPUs"
	run := runServerlessAgainst(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != testAppsPath+"/"+testAppID {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"type":"about:blank","title":"Unprocessable Entity","status":422,`+
			`"detail":"/configuration/shmSizeMib: `+limit+`",`+
			`"errors":[{"pointer":"/configuration/shmSizeMib","detail":"`+limit+`"}]}`)
	}, testAppsGroup, "scale", testAppID, testShmSizeFlag, "10000000")
	if got := printedError(t, run.err); !strings.Contains(got, limit) {
		t.Fatalf("printed %q, want it to name the limit", got)
	}
}
