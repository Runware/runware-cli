package serverless

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	testNewVolume      = "fp16-weights"
	testNewVolumePath  = testVolumesPath + "/" + testNewVolume
	testNothingRenamed = "nothing was renamed"
	testRenamedBody    = `{
		"id":"` + testVolumeID + `",
		"name":"` + testNewVolume + `",
		"environment":"production",
		"status":"live",
		"logicalBytes":0,
		"fileCount":0,
		"createdAt":"2026-11-01T09:00:00Z",
		"updatedAt":"2026-11-02T12:30:00Z"
	}`
	// testRenamedDescribedBody is the renamed Volume with the description
	// testNewDescription, as a rename that also set it returns it.
	testRenamedDescribedBody = `{
		"id":"` + testVolumeID + `",
		"name":"` + testNewVolume + `",
		"environment":"production",
		"description":"` + testNewDescription + `",
		"status":"live",
		"logicalBytes":0,
		"fileCount":0,
		"createdAt":"2026-11-01T09:00:00Z",
		"updatedAt":"2026-11-02T12:30:00Z"
	}`
	testNewDescription  = "fp16"
	testDescriptionFlag = "--" + descriptionFlag
	testNameRefused     = `{"type":"https://docs.runware.ai/serverless/errors#unprocessable-entity","title":"Unprocessable Entity","status":422,"detail":"/name: name is not allowed","errors":[{"detail":"name is not allowed","pointer":"/name"}]}`
)

func TestVolumesUpdateNameSendsTheIDItRead(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:   ok(testVolumeBody),
		"PATCH " + testSharedVolumePath: ok(testRenamedBody),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testNameFlag, testNewVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(api.requests) != 2 || api.requests[0].method != http.MethodGet || api.requests[1].method != http.MethodPatch {
		t.Fatalf("requests = %+v, want the read, then the rename", api.requests)
	}
	sent := api.sent(http.MethodPatch, testSharedVolumePath)
	if got := sent[0].query.Get(testVolumeIDParam); got != testVolumeID {
		t.Fatalf("volumeId = %q, want the id the Volume read returned, %s", got, testVolumeID)
	}
	if sent[0].body != `{"name":"`+testNewVolume+`"}` {
		t.Fatalf("body = %s, want only the new name", sent[0].body)
	}
	requireRow(t, run.stdout, colName, testNewVolume)
	requireRow(t, run.stdout, colID, testVolumeID)
	requireOutput(t, run.stderr, "Volume "+testVolume+" is now "+testNewVolume, "runware.yaml", "names "+testVolume+":")
}

func TestVolumesUpdateNamePrintsOnlyTheVolumeAsJSON(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:   ok(testVolumeBody),
		"PATCH " + testSharedVolumePath: ok(testRenamedBody),
	})

	run := runVolumes(t, api, testFormatJSON, strings.NewReader(""), testUpdateCommand, testVolume, testNameFlag, testNewVolume)

	if run.err != nil {
		t.Fatal(run.err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, run.stdout)
	}
	if got["name"] != testNewVolume || got["id"] != testVolumeID {
		t.Fatalf("json = %v, want the renamed Volume", got)
	}
	requireOutput(t, run.stderr, "runware.yaml")
}

// volumeRenameRefusal is one 'volumes update --name' that fails: the API's
// answers, what the error must and must not say, and how many renames it
// sends.
type volumeRenameRefusal struct {
	name      string
	args      []string
	responses map[string][]stubResponse
	want      []string
	avoid     []string
	renames   int
}

func TestVolumesUpdateNameRefusals(t *testing.T) {
	cases := []volumeRenameRefusal{
		{
			name: "new name taken",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: answer(http.StatusConflict, testNameTaken),
			},
			want:    []string{"a Volume named " + testNewVolume + " already exists in environment production", testNothingRenamed, "choose another name"},
			renames: 1,
		},
		{
			name: "no such Volume",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:     answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testNewVolumePath:        answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testVolumeSettings:       ok(`{"available":true}`),
				"GET /v1/environments/production": ok(`{"name":"production"}`),
			},
			want:  []string{"no Volume named " + testVolume, testNothingRenamed},
			avoid: []string{"may already have taken effect"},
		},
		{
			// A rename run again after its answer was lost finds the old
			// name free and the new one taken.
			name: "rename already taken effect",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testNewVolumePath:    ok(testRenamedBody),
			},
			want:  []string{"no Volume named " + testVolume, "one named " + testNewVolume + " exists", "an earlier rename may already have taken effect", "'runware serverless volumes show " + testNewVolume + "'"},
			avoid: []string{testNothingRenamed},
		},
		{
			// The hint addresses the environment the rename ran in.
			name: "rename already taken effect in another environment",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume, testEnvFlag, testEnvironment},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testNewVolumePath:    ok(testRenamedBody),
			},
			want:  []string{"in environment " + testEnvironment, "'runware serverless volumes show " + testNewVolume + " --env " + testEnvironment + "'"},
			avoid: []string{testNothingRenamed},
		},
		{
			// A failed read of the new name proves nothing: the earlier
			// rename may still have taken effect.
			name: "rename may have taken effect, new name unreadable",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testNewVolumePath:    answer(http.StatusInternalServerError, `{"title":"Internal Server Error","status":500}`),
			},
			want:  []string{"no Volume named " + testVolume, "reading " + testNewVolume + " failed", "an earlier rename may already have taken effect", "'runware serverless volumes show " + testNewVolume + "'"},
			avoid: []string{testNothingRenamed},
		},
		{
			// Only a 404 on the old name can mean an earlier rename; any
			// other failed read is the API's answer, and the new name is
			// not read.
			name: "read fails with a server error",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath: answer(http.StatusInternalServerError, `{"title":"Internal Server Error","status":500}`),
			},
			want:  []string{"Internal Server Error"},
			avoid: []string{"may already have taken effect"},
		},
		{
			// A PATCH without a readable answer may have renamed the Volume.
			name: "no readable answer to the rename",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: ok(`{"id":`),
			},
			want:    []string{"the rename may have taken effect", "'runware serverless volumes show " + testNewVolume + "' before running it again"},
			avoid:   []string{testNothingRenamed},
			renames: 1,
		},
		{
			// The rename names the Volume by the id read, so its 404 says
			// that Volume changed, whether or not another now has the name.
			name: "Volume renamed or deleted between the read and the rename",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testVolumeSettings:     ok(`{"available":true}`),
			},
			want:    []string{"the Volume named " + testVolume + " (id " + testVolumeID + ") in environment production was renamed or deleted after it was read", testNothingRenamed, "find it by its id with 'runware serverless volumes list'"},
			avoid:   []string{"no Volume named"},
			renames: 1,
		},
		{
			// Without the settings the cause is unknown, so the API's own
			// answer stands.
			name: "rename 404 with unreadable settings",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: answer(http.StatusNotFound, testVolumeNotFound),
				"GET " + testVolumeSettings:     answer(http.StatusInternalServerError, `{"title":"Internal Server Error","status":500}`),
			},
			want:    []string{"volume not found"},
			avoid:   []string{"renamed or deleted"},
			renames: 1,
		},
		{
			// Shared Volumes made unavailable between the read and the rename
			// answers 404 too; the line names that cause.
			name: "Volumes made unavailable between the read and the rename",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testNewVolume},
			responses: map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: answer(http.StatusNotFound, testNoRoute),
				"GET " + testVolumeSettings:     ok(testSettingsDisabled),
			},
			want:    []string{testNotEnabled, testNothingRenamed},
			avoid:   []string{"renamed or deleted"},
			renames: 1,
		},
		{
			name:  "invalid name",
			args:  []string{testUpdateCommand, "Model-Weights", testNameFlag, testNewVolume},
			want:  []string{"volume name must be"},
			avoid: []string{testNameFlag + ":"},
		},
		{
			name: "invalid new name",
			args: []string{testUpdateCommand, testVolume, testNameFlag, "Weights"},
			want: []string{testNameFlag + ": volume name must be"},
		},
		{
			// An empty variable in a script is no rename to skip: it is
			// refused, and the description sent with it is not applied.
			name: "empty new name",
			args: []string{testUpdateCommand, testVolume, testNameFlag, "", testDescriptionFlag, testNewDescription},
			want: []string{testNameFlag + ": volume name must be"},
		},
		{
			name: "same name",
			args: []string{testUpdateCommand, testVolume, testNameFlag, testVolume},
			want: []string{"current name"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newVolumeAPI(t, tc.responses)

			run := runVolumesTable(t, api, tc.args...)

			requireErr(t, run, tc.want...)
			for _, a := range tc.avoid {
				if strings.Contains(run.err.Error(), a) {
					t.Errorf("err = %q, want no %q", run.err, a)
				}
			}
			if got := len(api.sent(http.MethodPatch, testSharedVolumePath)); got != tc.renames {
				t.Fatalf("renames sent = %d, want %d", got, tc.renames)
			}
			if run.stdout != "" {
				t.Fatalf("stdout = %q, want nothing on a refusal", run.stdout)
			}
		})
	}
}

// A 422 the API answers to a rename, should its rules ever differ from the
// CLI's pattern, reaches the user as every serverless 422 does, with the
// member each entry points at, and nothing else is sent or printed.
func TestVolumesUpdateNameShowsTheAPIsRefusalOfTheName(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:   ok(testVolumeBody),
		"PATCH " + testSharedVolumePath: answer(http.StatusUnprocessableEntity, testNameRefused),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testNameFlag, testNewVolume)

	if run.err == nil {
		t.Fatalf("err = nil, want the API's 422; stdout:\n%s", run.stdout)
	}
	if !strings.Contains(run.err.Error(), "/name: name is not allowed") {
		t.Fatalf("err = %q, want the refusal pointing at /name", run.err)
	}
	if got := len(api.sent(http.MethodPatch, testSharedVolumePath)); got != 1 {
		t.Fatalf("renames sent = %d, want 1", got)
	}
	if run.stdout != "" || strings.Contains(run.stderr, "is now") {
		t.Fatalf("stdout = %q, stderr = %q, want no Volume and no rename note on a refusal", run.stdout, run.stderr)
	}
}

func TestVolumesUpdateNameAndDescriptionSendOnePatch(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:   ok(testVolumeBody),
		"PATCH " + testSharedVolumePath: ok(testRenamedDescribedBody),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testNameFlag, testNewVolume, testDescriptionFlag, testNewDescription)

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodPatch, testSharedVolumePath)
	if len(sent) != 1 || sent[0].body != `{"description":"fp16","name":"`+testNewVolume+`"}` ||
		sent[0].query.Get(testVolumeIDParam) != testVolumeID {
		t.Fatalf("requests = %+v, want one PATCH with both fields and the id read", sent)
	}
	requireOutput(t, run.stderr, "Volume "+testVolume+" is now "+testNewVolume)
}

func TestVolumesUpdateDescriptionAloneReadsNothing(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"PATCH " + testSharedVolumePath: ok(testVolumeBody),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testDescriptionFlag, "fp16")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(api.requests) != 1 || api.requests[0].method != http.MethodPatch || api.requests[0].query.Has(testVolumeIDParam) {
		t.Fatalf("requests = %+v, want one PATCH without volumeId", api.requests)
	}
	if strings.Contains(run.stderr, "runware.yaml") {
		t.Fatalf("a description update printed the rename note:\n%s", run.stderr)
	}
}

func TestVolumesUpdateNameAndClearSendOnePatch(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"GET " + testSharedVolumePath:   ok(testVolumeBody),
		"PATCH " + testSharedVolumePath: ok(testRenamedBody),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testNameFlag, testNewVolume, testClearFlag, "description")

	if run.err != nil {
		t.Fatal(run.err)
	}
	sent := api.sent(http.MethodPatch, testSharedVolumePath)
	if len(sent) != 1 || sent[0].body != `{"description":null,"name":"`+testNewVolume+`"}` {
		t.Fatalf("requests = %+v, want one PATCH that renames and clears the description", sent)
	}
	requireRow(t, run.stdout, colName, testNewVolume)
	requireOutput(t, run.stderr, "Volume "+testVolume+" is now "+testNewVolume)
}

// The Volume's own name is no rename: the description sent with it is still
// applied, with no read and no volumeId, so a script that repeats both works.
func TestVolumesUpdateSameNameStillAppliesTheDescription(t *testing.T) {
	api := newVolumeAPI(t, map[string][]stubResponse{
		"PATCH " + testSharedVolumePath: ok(testVolumeBody),
	})

	run := runVolumesTable(t, api, testUpdateCommand, testVolume, testNameFlag, testVolume, testDescriptionFlag, "fp16")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(api.requests) != 1 || api.requests[0].method != http.MethodPatch ||
		api.requests[0].body != `{"description":"fp16"}` || api.requests[0].query.Has(testVolumeIDParam) {
		t.Fatalf("requests = %+v, want one PATCH of the description alone", api.requests)
	}
	if strings.Contains(run.stderr, "is now") {
		t.Fatalf("a description update printed the rename note:\n%s", run.stderr)
	}
}

// A Volume that already has the new name, because another caller renamed it
// between the read and the rename, comes back unchanged: the description this
// update sent is not applied, and update says so instead of reporting success.
// unappliedDescription is a rename's description flags and the Volume the
// API returns without them applied.
type unappliedDescription struct {
	args     []string
	returned string
}

func TestVolumesUpdateNameReportsAnUnappliedDescription(t *testing.T) {
	cases := map[string]unappliedDescription{
		"description not set": {
			args:     []string{testDescriptionFlag, testNewDescription},
			returned: testRenamedBody,
		},
		"description not cleared": {
			args:     []string{testClearFlag, descriptionField},
			returned: testRenamedDescribedBody,
		},
		"another description kept": {
			args:     []string{testDescriptionFlag, "fp32"},
			returned: testRenamedDescribedBody,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			api := newVolumeAPI(t, map[string][]stubResponse{
				"GET " + testSharedVolumePath:   ok(testVolumeBody),
				"PATCH " + testSharedVolumePath: ok(tc.returned),
			})

			args := append([]string{testUpdateCommand, testVolume, testNameFlag, testNewVolume}, tc.args...)
			run := runVolumesTable(t, api, args...)

			requireErr(t, run, "volume "+testVolume+" is now "+testNewVolume, "its description was not changed", "'runware serverless volumes update "+testNewVolume+"' with --description or --clear description")
			// The rename took effect, so the Volume is printed for a script
			// to read, though the command fails.
			requireRow(t, run.stdout, colName, testNewVolume)
			// The rename did happen, so the references to the old name still
			// need updating.
			requireOutput(t, run.stderr, "Volume "+testVolume+" is now "+testNewVolume, "runware.yaml")
		})
	}
}
