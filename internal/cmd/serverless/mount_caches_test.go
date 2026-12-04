package serverless

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

const (
	testModelsPath   = "/models"
	testCacheMount   = "kind=cache,mountPath=/weights"
	testAppCacheJSON = `[{"kind":"cache","mountPath":"/weights"}]`
)

// TestParseMountSpecLongForm reads the long --mount form in the API's own
// fields, and refuses what the API would refuse, naming the value.
func TestParseMountSpecLongForm(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    serverlessapi.VolumeMount
		wantErr string
	}{
		{raw: testCacheMount, want: serverlessapi.VolumeMount{Kind: serverlessapi.VolumeMountKindCache, MountPath: testVolumePath}},
		{raw: "mountPath=/weights,kind=cache", want: serverlessapi.VolumeMount{Kind: serverlessapi.VolumeMountKindCache, MountPath: testVolumePath}},
		{raw: "kind=volume,name=model-weights,mountPath=/models", want: serverlessapi.VolumeMount{Kind: serverlessapi.VolumeMountKindVolume, Name: testVolume, MountPath: testModelsPath}},
		{raw: "kind=volume,name=model-weights,mountPath=/models,readOnly=true", want: serverlessapi.VolumeMount{Kind: serverlessapi.VolumeMountKindVolume, Name: testVolume, MountPath: testModelsPath}},
		{raw: "model-weights:/models", want: serverlessapi.VolumeMount{Kind: serverlessapi.VolumeMountKindVolume, Name: testVolume, MountPath: testModelsPath}},
		{raw: "mountPath=/weights", wantErr: "kind is required"},
		{raw: "kind=bucket,mountPath=/weights", wantErr: `kind "bucket" is not volume or cache`},
		{raw: "kind=cache,mountPath=/weights,size=1", wantErr: `unknown key "size"`},
		{raw: "kind=cache,kind=cache,mountPath=/weights", wantErr: "kind is given twice"},
		{raw: "kind=cache,name=w,mountPath=/weights", wantErr: "a cache takes no name"},
		{raw: "kind=cache,mountPath=/weights,readOnly=true", wantErr: "a cache is writable"},
		{raw: "kind=volume,mountPath=/models", wantErr: "kind=volume needs name"},
		{raw: "kind=volume,name=Bad_Name,mountPath=/models", wantErr: "Volume name"},
		{raw: "kind=volume,name=w,mountPath=/models,readOnly=false", wantErr: "readOnly can only be true"},
		{raw: "kind=cache", wantErr: "mountPath is required"},
		{raw: "kind=cache,,mountPath=/weights", wantErr: "want key=value pairs"},
		{raw: "kind=,mountPath=/weights", wantErr: "want key=value pairs"},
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

// TestCacheMountsShareThePathRules: --volume and a --mount cache are one kind
// of entry, judged with the Shared Volumes as one set.
func TestCacheMountsShareThePathRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		volumes       []string
		mounts        []string
		wantErr       string
		wantFlagNamed string
	}{
		{name: "same cache twice", volumes: []string{testVolumePath}, mounts: []string{testCacheMount}, wantErr: "declares the same cache", wantFlagNamed: "--volume"},
		{name: "cache inside a cache", mounts: []string{testCacheMount, "kind=cache,mountPath=/weights/a"}, wantErr: "overlaps the cache"},
		{name: "Volume inside a cache", mounts: []string{testCacheMount, "w:/weights/models"}, wantErr: "overlaps"},
		{name: "cache on a reserved path", mounts: []string{"kind=cache,mountPath=/data"}, wantErr: "reserved by the platform"},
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

	_, err := runMountDeploy(t, sourceArgs(t, testMountFlag, "kind=cache,mountPath=/other")...)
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
		{Kind: serverlessapi.VolumeMountKindVolume, Name: testVolume, MountPath: testModelsPath},
		{Kind: serverlessapi.VolumeMountKindCache, MountPath: testVolumePath},
	}
	if got, want := formatMounts(&mounts), "model-weights:/models, kind=cache,mountPath=/weights"; got != want {
		t.Fatalf("formatMounts = %q, want %q", got, want)
	}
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
	if got, want := strings.Join(manifest.mountFlags(), " "), "kind=cache,mountPath=/weights kind=volume,name=model-weights,mountPath=/models,readOnly=true"; got != want {
		t.Fatalf("mountFlags = %q, want %q", got, want)
	}
	if len(manifest.Volumes) != 1 || manifest.Volumes[0] != "/legacy" {
		t.Fatalf("volumes = %v", manifest.Volumes)
	}

	for _, tc := range []struct {
		name, body, wantErr string
	}{
		{"cache with a name", "mounts:\n  - kind: cache\n    name: w\n    mountPath: /weights\n", "mounts[0]"},
		{"Volume without a name", "mounts:\n  - kind: volume\n    mountPath: /models\n", "mounts[0]"},
		{"missing kind", "mounts:\n  - mountPath: /weights\n", "kind is required"},
		{"value with a comma", "mounts:\n  - kind: cache\n    mountPath: /a,kind=volume\n", "comma or an equals sign"},
		{"unknown key", "mounts:\n  - kind: cache\n    mountPath: /weights\n    size: 1\n", "size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := manifestError(t, head+tc.body); !strings.Contains(err, tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
