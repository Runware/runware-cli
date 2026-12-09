package serverless

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

const (
	testOtherCacheMount = "kind=cache,mountPath=/other"
	testModelsPath      = "/models"
	testCacheMount      = "kind=cache,mountPath=/weights"
	testAppCacheJSON    = `[{"kind":"cache","mountPath":"/weights"}]`
	testCacheWritable   = "a cache is writable"
)

// parseMountSpecCase is one --mount value and what it should read as.
type parseMountSpecCase struct {
	raw     string
	want    serverlessapi.VolumeMount
	wantErr string
}

func cacheEntry(mountPath string) serverlessapi.VolumeMount {
	return serverlessapi.VolumeMount{
		Kind:      serverlessapi.VolumeMountKindCache,
		MountPath: mountPath,
	}
}

// testVolumeEntry is the mount of the Volume testVolume at testModelsPath.
var testVolumeEntry = serverlessapi.VolumeMount{
	Kind:      serverlessapi.VolumeMountKindVolume,
	Name:      testVolume,
	MountPath: testModelsPath,
}

// TestParseMountSpecLongForm reads the long --mount form in the API's own
// fields, and refuses what the API would refuse, naming the value.
func TestParseMountSpecLongForm(t *testing.T) {
	for _, tc := range []parseMountSpecCase{
		{
			raw:  testCacheMount,
			want: cacheEntry(testVolumePath),
		},
		{
			raw:  "mountPath=/other,kind=cache",
			want: cacheEntry("/other"),
		},
		{
			raw:  "kind=volume,name=model-weights,mountPath=/models",
			want: testVolumeEntry,
		},
		{
			raw:  "kind=volume,name=model-weights,mountPath=/models,readOnly=true",
			want: testVolumeEntry,
		},
		{
			raw:  "model-weights:/models",
			want: testVolumeEntry,
		},
		{
			raw:     "mountPath=/weights",
			wantErr: "kind is required",
		},
		{
			raw:     "kind=bucket,mountPath=/weights",
			wantErr: `kind "bucket" is not volume or cache`,
		},
		{
			raw:     "kind=cache,mountPath=/weights,size=1",
			wantErr: `unknown key "size"`,
		},
		{
			raw:     "kind=cache,kind=cache,mountPath=/weights",
			wantErr: "kind is given twice",
		},
		{
			raw:     "kind=cache,name=w,mountPath=/weights",
			wantErr: "a cache takes no name",
		},
		{
			raw:     "kind=cache,mountPath=/weights,readOnly=true",
			wantErr: testCacheWritable,
		},
		{
			raw:     "kind=cache,mountPath=/weights,readOnly=false",
			wantErr: testCacheWritable,
		},
		{
			raw:     "kind=volume,mountPath=/models",
			wantErr: "kind=volume needs name",
		},
		{
			raw:     "kind=volume,name=Bad_Name,mountPath=/models",
			wantErr: "Volume name",
		},
		{
			raw:     "kind=volume,name=w,mountPath=/models,readOnly=false",
			wantErr: "readOnly can only be true",
		},
		{
			raw:     "kind=cache",
			wantErr: "mountPath is required",
		},
		{
			raw:     "kind=cache,,mountPath=/weights",
			wantErr: "want key=value pairs",
		},
		{
			raw:     "kind=,mountPath=/weights",
			wantErr: "want key=value pairs",
		},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := parseMountSpec(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("err = %v, want one naming %q and saying %q", err, tc.raw, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMountSpec: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// cachePathRuleCase is a pair of flag lists the path rules refuse.
type cachePathRuleCase struct {
	name          string
	volumes       []string
	mounts        []string
	wantErr       string
	wantFlagNamed string
}

// TestCacheMountsShareThePathRules: --volume and a --mount cache are one kind
// of entry, judged with the Shared Volumes as one set.
func TestCacheMountsShareThePathRules(t *testing.T) {
	for _, tc := range []cachePathRuleCase{
		{
			name:          "same cache twice",
			volumes:       []string{testVolumePath},
			mounts:        []string{testCacheMount},
			wantErr:       "declares the same cache",
			wantFlagNamed: "--volume",
		},
		{
			name:    "cache inside a cache",
			mounts:  []string{testCacheMount, "kind=cache,mountPath=/weights/a"},
			wantErr: "overlaps the cache",
		},
		{
			name:    "Volume inside a cache",
			mounts:  []string{testCacheMount, "w:/weights/models"},
			wantErr: "overlaps",
		},
		{
			name:    "cache on a reserved path",
			mounts:  []string{"kind=cache,mountPath=/data"},
			wantErr: "reserved by the platform",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildSandboxPaths(tc.volumes, tc.mounts)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), tc.wantFlagNamed) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestUpdateMountsSendOnlyTheSharedVolumes: an update replaces the Shared
// Volume entries and never sends a cache, which the app keeps.
func TestUpdateMountsSendOnlyTheSharedVolumes(t *testing.T) {
	requested, err := buildSandboxPaths([]string{"/legacy"}, []string{testCacheMount, "w:/models"})
	if err != nil {
		t.Fatalf("buildSandboxPaths: %v", err)
	}
	if got := requested.updateMounts(false); got == nil || len(*got) != 1 || (*got)[0].Name != "w" {
		t.Fatalf("update mounts = %v, want only the Shared Volume", got)
	}
	if got := requested.updateMounts(true); got == nil || len(*got) != 0 {
		t.Fatalf("update mounts with --no-mounts = %v, want an empty list", got)
	}
	caches, err := buildSandboxPaths(nil, []string{testCacheMount})
	if err != nil {
		t.Fatalf("buildSandboxPaths: %v", err)
	}
	if got := caches.updateMounts(false); got != nil {
		t.Fatalf("update mounts of caches alone = %v, want none sent, so the app keeps its mounts", *got)
	}
}

// requestCase is a named list of --mount values.
type requestCase struct {
	name   string
	mounts []string
}

// TestUpdateMountsLeavesTheRequestAlone: the deploy reads the request again
// after updateMounts, to decide whether it needs Shared Volume access, so
// taking the caches out of the update must not change the request's entries.
func TestUpdateMountsLeavesTheRequestAlone(t *testing.T) {
	for _, tc := range []requestCase{
		{
			name:   "caches alone",
			mounts: []string{testCacheMount},
		},
		{
			name:   "caches before a Shared Volume",
			mounts: []string{testCacheMount, testOtherCacheMount, testMountWeights},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requested, err := buildSandboxPaths(nil, tc.mounts)
			if err != nil {
				t.Fatalf("buildSandboxPaths: %v", err)
			}
			before := slices.Clone(requested.entries)
			hadVolumes := requested.hasVolumes()
			for _, removeMounts := range []bool{false, true} {
				requested.updateMounts(removeMounts)
				if !slices.Equal(requested.entries, before) {
					t.Fatalf("entries after updateMounts(%t) = %+v, want %+v", removeMounts, requested.entries, before)
				}
				if got := requested.hasVolumes(); got != hadVolumes {
					t.Fatalf("hasVolumes after updateMounts(%t) = %t, want %t", removeMounts, got, hadVolumes)
				}
			}
		})
	}
}

// TestDeployUpdateWithCachesNeedsNoSharedVolumeAccess: an update that repeats
// the app's cache asks for no Shared Volume, so an organization without
// access is neither checked nor refused.
func TestDeployUpdateWithCachesNeedsNoSharedVolumeAccess(t *testing.T) {
	stub := &mountStub{
		t:         t,
		exists:    true,
		noAccess:  true,
		appMounts: testAppCacheJSON,
	}
	stub.serve()

	if _, err := runMountDeploy(t, sourceArgs(t, testMountFlag, testCacheMount)...); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	for _, request := range stub.requests {
		if strings.HasSuffix(request, testVolumeSettings) {
			t.Fatalf("requests = %v, want no settings read", stub.requests)
		}
	}
	if _, ok := stub.write["mounts"]; ok {
		t.Fatalf("update = %v, want no mounts field", stub.write)
	}
}

// TestDeployUpdateDoesNotTakeASharedVolumeForACache: a Shared Volume at the
// path of a requested cache is not that cache, so the update is refused as one
// that adds a cache.
func TestDeployUpdateDoesNotTakeASharedVolumeForACache(t *testing.T) {
	stub := &mountStub{
		t:         t,
		exists:    true,
		appMounts: `[{"kind":"volume","name":"model-weights","mountPath":"/weights","readOnly":true}]`,
	}
	stub.serve()

	_, err := runMountDeploy(t, sourceArgs(t, testMountFlag, testCacheMount)...)
	if err == nil || !strings.Contains(err.Error(), cachesSetAtCreate) {
		t.Fatalf("err = %v, want %q", err, cachesSetAtCreate)
	}
	if stub.uploads != 0 || stub.write != nil {
		t.Fatalf("uploads = %d, write = %v, want neither", stub.uploads, stub.write)
	}
}

// TestDeployUpdateKeepsCachesOutOfTheWrite: an update that repeats the app's
// cache beside a Shared Volume sends only the Shared Volume.
func TestDeployUpdateKeepsCachesOutOfTheWrite(t *testing.T) {
	stub := &mountStub{
		t:         t,
		exists:    true,
		appMounts: testAppCacheJSON,
	}
	stub.serve()

	if _, err := runMountDeploy(t, sourceArgs(t, testMountFlag, testCacheMount, testMountFlag, testMountWeights)...); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if got, want := string(stub.write["mounts"]), `[{"kind":"volume","mountPath":"/models","name":"model-weights"}]`; got != want {
		t.Fatalf("mounts = %s, want %s", got, want)
	}
}

// TestDeployUpdateRefusesANewCache: caches are set at create, so a cache the app
// does not have is refused before anything is uploaded.
func TestDeployUpdateRefusesANewCache(t *testing.T) {
	stub := &mountStub{
		t:         t,
		exists:    true,
		appMounts: testAppCacheJSON,
	}
	stub.serve()

	_, err := runMountDeploy(t, sourceArgs(t, testMountFlag, testOtherCacheMount)...)
	if err == nil || !strings.Contains(err.Error(), cachesSetAtCreate) {
		t.Fatalf("err = %v, want %q", err, cachesSetAtCreate)
	}
	if stub.uploads != 0 || stub.write != nil {
		t.Fatalf("uploads = %d, write = %v, want neither", stub.uploads, stub.write)
	}
}

// TestDeployWithoutSourceRefusesCachesAlone: a deploy without a source changes
// only the Shared Volume mounts, so caches alone leave it nothing to do.
func TestDeployWithoutSourceRefusesCachesAlone(t *testing.T) {
	stub := &mountStub{
		t:         t,
		exists:    true,
		appMounts: testAppCacheJSON,
	}
	stub.serve()

	_, err := runMountDeploy(t, testIDFlag, testAppID, testMountFlag, testCacheMount)
	if err == nil || !strings.Contains(err.Error(), "nothing to change") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if stub.write != nil {
		t.Fatalf("write = %v, want none", stub.write)
	}
}

// TestDeployCachesNeedNoSharedVolumeAccess: caches are generally available, so
// a create with caches alone neither checks access nor is refused for it.
func TestDeployCachesNeedNoSharedVolumeAccess(t *testing.T) {
	stub := &mountStub{
		t:        t,
		noAccess: true,
	}
	stub.serve()

	if _, err := runMountDeploy(t, sourceArgs(t, testGPUTypeFlag, testGPUType, testMountFlag, testCacheMount)...); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	for _, request := range stub.requests {
		if strings.HasSuffix(request, testVolumeSettings) {
			t.Fatalf("requests = %v, want no settings read", stub.requests)
		}
	}
	if got, want := string(stub.write["mounts"]), testAppCacheJSON; got != want {
		t.Fatalf("mounts = %s, want %s", got, want)
	}
}

// TestDeployVolumeFlagIsDeprecated: --volume still declares a cache and says
// what replaces it.
func TestDeployVolumeFlagIsDeprecated(t *testing.T) {
	stub := &mountStub{t: t}
	stub.serve()

	cmd := newDeployCmd(log.New(io.Discard))
	// Cobra prints a flag's deprecation where the command prints, which is
	// stderr unless an output is set.
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	cmd.SetOut(&stderr)
	cmd.PersistentFlags().String("format", testTableFormat, "")
	cmd.SetArgs(sourceArgs(t, testGPUTypeFlag, testGPUType, testVolumeFlag, testVolumePath))
	if _, err := captureStdout(t, cmd.Execute); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if !strings.Contains(stderr.String(), "--mount kind=cache,mountPath=") {
		t.Fatalf("stderr = %q, want the deprecation naming --mount kind=cache", stderr.String())
	}
	if got, want := string(stub.write["mounts"]), testAppCacheJSON; got != want {
		t.Fatalf("mounts = %s, want %s", got, want)
	}
}

// TestFormatMountsPrintsTheFlagForEachKind: a table value is the --mount flags
// that would ask for the mounts again.
func TestFormatMountsPrintsTheFlagForEachKind(t *testing.T) {
	mounts := []serverlessapi.VolumeMount{
		testVolumeEntry,
		cacheEntry(testVolumePath),
	}
	if got, want := formatMounts(&mounts), "model-weights:/models, kind=cache,mountPath=/weights"; got != want {
		t.Fatalf("formatMounts = %q, want %q", got, want)
	}
}

// manifestMountErrorCase is a mounts body runware.yaml refuses.
type manifestMountErrorCase struct {
	name    string
	body    string
	wantErr string
}

// TestManifestMounts reads mounts in the API's shape, refuses an entry the API
// would refuse, and keeps volumes as the deprecated list of cache paths.
func TestManifestMounts(t *testing.T) {
	const head = "configVersion: 1\nid: " + testManifestID + "\nsource:\n  type: code\n  entry: " + testEntryFile + "\n"
	manifest := readManifestBody(t, head+`mounts:
  - kind: cache
    mountPath: /weights
  - kind: volume
    name: model-weights
    mountPath: /models
    readOnly: true
volumes:
  - /legacy
`)
	if got, want := strings.Join(append(manifest.mountFlagsOfKind(true), manifest.mountFlagsOfKind(false)...), " "), "kind=cache,mountPath=/weights kind=volume,name=model-weights,mountPath=/models,readOnly=true"; got != want {
		t.Fatalf("mountFlags = %q, want %q", got, want)
	}
	if len(manifest.Volumes) != 1 || manifest.Volumes[0] != "/legacy" {
		t.Fatalf("volumes = %v", manifest.Volumes)
	}

	for _, tc := range []manifestMountErrorCase{
		{
			name:    "cache with a name",
			body:    "mounts:\n  - kind: cache\n    name: w\n    mountPath: /weights\n",
			wantErr: "mounts[0]",
		},
		{
			name:    "Volume without a name",
			body:    "mounts:\n  - kind: volume\n    mountPath: /models\n",
			wantErr: "mounts[0]",
		},
		{
			name:    "cache with readOnly true",
			body:    "mounts:\n  - kind: cache\n    mountPath: /weights\n    readOnly: true\n",
			wantErr: testCacheWritable,
		},
		{
			name:    "cache with readOnly false",
			body:    "mounts:\n  - kind: cache\n    mountPath: /weights\n    readOnly: false\n",
			wantErr: testCacheWritable,
		},
		{
			name:    "Volume with readOnly false",
			body:    "mounts:\n  - kind: volume\n    name: model-weights\n    mountPath: /models\n    readOnly: false\n",
			wantErr: "readOnly can only be true",
		},
		{
			name:    "missing kind",
			body:    "mounts:\n  - mountPath: /weights\n",
			wantErr: "kind is required",
		},
		{
			name:    "value with a comma",
			body:    "mounts:\n  - kind: cache\n    mountPath: /a,kind=volume\n",
			wantErr: "comma or an equals sign",
		},
		{
			name:    "unknown key",
			body:    "mounts:\n  - kind: cache\n    mountPath: /weights\n    size: 1\n",
			wantErr: "size",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := manifestError(t, head+tc.body); !strings.Contains(err, tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// deployFromManifest deploys an archive holding manifest and an entry file with
// --from and extra flags, and returns the create the API received and what the
// command printed to stderr.
func deployFromManifest(t *testing.T, manifest string, extra ...string) (serverlessapi.AppCreate, string) {
	t.Helper()
	from := serveArchive(t, buildTestArchive(t, []archiveEntry{
		{
			name: manifestFile,
			body: manifest,
		},
		{
			name: testModelFile,
			body: testPySource,
		},
	}))
	var created serverlessapi.AppCreate
	serveSourceUpload := newSourceUploadStub(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSourceUpload(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == testVolumeSettings:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, testSettingsEnabled)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/apps/"):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"Not Found","status":404}`)
		case r.Method == http.MethodPost && r.URL.Path == testAppsPath:
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Errorf("decode create: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, activeAppBody(""))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	t.Setenv("RUNWARE_API_KEY", "test-key")
	t.Setenv("RUNWARE_SERVERLESS_BASE_URL", api.URL)

	cmd := newDeployCmd(log.New(io.Discard))
	var stderr bytes.Buffer
	cmd.SetOut(&stderr)
	cmd.SetErr(&stderr)
	cmd.PersistentFlags().String("format", testTableFormat, "")
	cmd.SetArgs(append([]string{testFromFlag, from}, extra...))
	if _, err := captureStdout(t, cmd.Execute); err != nil {
		t.Fatalf("deploy %s: %v", testFromFlag, err)
	}
	return created, stderr.String()
}

// sentMounts renders a create's mounts as kind:name:path, in order.
func sentMounts(create serverlessapi.AppCreate) string {
	if create.Mounts == nil {
		return "none"
	}
	parts := make([]string, 0, len(*create.Mounts))
	for _, m := range *create.Mounts {
		parts = append(parts, string(m.Kind)+":"+m.Name+":"+m.MountPath)
	}
	return strings.Join(parts, ",")
}

// fromMountsCase is a --from deploy whose flags meet the manifest's mounts.
type fromMountsCase struct {
	name     string
	manifest string
	flags    []string
	want     string
	warns    bool
}

// TestDeployFromFlagsReplaceTheManifestsMountsByKind: a --mount or --volume
// replaces the manifest's entries of its own kind and keeps the others, so
// adding a Shared Volume to an example keeps the example's cache, which could
// not be added once the app exists. The deprecated volumes key still declares
// caches, with a warning.
func TestDeployFromFlagsReplaceTheManifestsMountsByKind(t *testing.T) {
	const head = "configVersion: 1\nid: " + testAppID + "\nsource:\n  type: code\n  entry: " + testModelFile + "\ncompute:\n  gpuType: " + testGPUType + "\n"
	const cacheManifest = head + "mounts:\n  - kind: cache\n    mountPath: /weights\n"
	const bothManifest = cacheManifest + "  - kind: volume\n    name: " + testVolume + "\n    mountPath: /models\n"
	for _, tc := range []fromMountsCase{
		{
			name:     "the manifest alone",
			manifest: cacheManifest,
			want:     "cache::/weights",
		},
		{
			name:     "a Shared Volume keeps the manifest's cache",
			manifest: cacheManifest,
			flags:    []string{testMountFlag, testMountWeights},
			want:     "volume:model-weights:/models,cache::/weights",
		},
		{
			name:     "a cache replaces the manifest's cache",
			manifest: cacheManifest,
			flags:    []string{testMountFlag, testOtherCacheMount},
			want:     "cache::/other",
		},
		{
			name:     "a --volume replaces the manifest's cache",
			manifest: cacheManifest,
			flags:    []string{testVolumeFlag, "/other"},
			want:     "cache::/other",
		},
		{
			name:     "a cache keeps the manifest's Shared Volume",
			manifest: bothManifest,
			flags:    []string{testMountFlag, testOtherCacheMount},
			want:     "cache::/other,volume:model-weights:/models",
		},
		{
			name:     "a Shared Volume replaces the manifest's and keeps its cache",
			manifest: bothManifest,
			flags:    []string{testMountFlag, "tokenizer:/tok"},
			want:     "volume:tokenizer:/tok,cache::/weights",
		},
		{
			name:     "the deprecated volumes key",
			manifest: head + "volumes:\n  - /weights\n",
			want:     "cache::/weights",
			warns:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created, stderr := deployFromManifest(t, tc.manifest, tc.flags...)
			if created.Volumes != nil {
				t.Fatalf("volumes = %v, want none sent", *created.Volumes)
			}
			if got := sentMounts(created); got != tc.want {
				t.Fatalf("mounts = %s, want %s", got, tc.want)
			}
			if warned := strings.Contains(stderr, "volumes is deprecated"); warned != tc.warns {
				t.Fatalf("stderr = %q, want the volumes deprecation: %v", stderr, tc.warns)
			}
		})
	}
}

// TestUpdateNamesACacheItDoesNotHoldOnce: --volume and a --mount cache are
// judged together, under --volume's name.
func TestUpdateNamesACacheItDoesNotHoldOnce(t *testing.T) {
	cmd := newDeployCmd(nil)
	if err := cmd.ParseFlags([]string{testVolumeFlag, testVolumePath, testMountFlag, testOtherCacheMount}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	app := &serverlessapi.App{
		Mounts: &[]serverlessapi.VolumeMount{
			cacheEntry(testVolumePath),
		},
	}
	err := validateUpdateDeployFlags(cmd, app)
	if err == nil || !strings.Contains(err.Error(), testVolumeFlag) || strings.Contains(err.Error(), "--"+mountFlag+" kind=cache") ||
		strings.Count(err.Error(), cachesSetAtCreate) != 1 {
		t.Fatalf("err = %v, want --volume named once with the hint once", err)
	}
}

// TestDeployFromNamesTheManifestInAConflict: an entry the deploy kept from
// runware.yaml is named by its key, not as a flag the person never typed.
func TestDeployFromNamesTheManifestInAConflict(t *testing.T) {
	const manifest = "configVersion: 1\nid: " + testAppID + "\nsource:\n  type: code\n  entry: " + testModelFile +
		"\ncompute:\n  gpuType: " + testGPUType + "\nmounts:\n  - kind: cache\n    mountPath: /weights\n"
	from := serveArchive(t, buildTestArchive(t, []archiveEntry{
		{
			name: manifestFile,
			body: manifest,
		},
		{
			name: testModelFile,
			body: testPySource,
		},
	}))
	cmd := newDeployCmd(log.New(io.Discard))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{testFromFlag, from, testMountFlag, "model-weights:/weights"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), manifestFile+" mounts") || strings.Contains(err.Error(), `--mount "kind=cache`) {
		t.Fatalf("err = %v, want the conflict to name %s mounts", err, manifestFile)
	}
}
