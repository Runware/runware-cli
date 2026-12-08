package serverless

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
)

// Volume limits, mirrored from the server. A local copy is worth its upkeep: a
// code deployment can build for up to ninety minutes, and learning only then
// that two mounts overlap is the whole of that wait wasted. The server validates
// every request independently regardless -- this is a courtesy, not a boundary.
const (
	// maxVolumes counts --volume and --mount entries together: the server
	// holds both lists to one limit.
	maxVolumes             = 30
	maxVolumeMountPathLen  = 2048
	maxVolumePathComponent = 255
	// The characters the server's mountPath pattern allows besides letters and
	// digits: ^/[A-Za-z0-9._/+@-]+$
	volumeMountPathExtra = "._-/+@"
)

const (
	volumeFlag   = "volume"
	mountFlag    = "mount"
	noMountsFlag = "no-mounts"
)

// volumeNamePattern is the server's VolumeName rule.
var volumeNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// errVolumeName rejects a name volumeNamePattern does not match.
var errVolumeName = errors.New("volume name must be 1-63 lowercase letters, digits, hyphens, underscores or periods, starting with a letter or digit")

// sandboxPath is one requested path inside the sandbox, with the flag or the
// runware.yaml key that asked for it, so an error can name what the person has
// to change.
type sandboxPath struct {
	flag  string
	raw   string
	clean string
	cache bool
}

// sandboxMounts is what the mount flags of one deploy ask for: every entry of
// the request's mounts, caches and Shared Volumes alike, in the order the
// flags gave them.
type sandboxMounts struct {
	entries []serverlessapi.VolumeMount
}

// all is the mounts a create sends: nil when nothing was asked for, since an
// explicit [] is a different statement from saying nothing.
func (m sandboxMounts) all() *[]serverlessapi.VolumeMount {
	if len(m.entries) == 0 {
		return nil
	}
	return &m.entries
}

// updateMounts is the mounts an update sends: the Shared Volume entries, which
// replace the app's, an empty list with --no-mounts, or nil to keep them when
// no Shared Volume entry was asked for. The caches are never sent: the app
// keeps its own, and requestedCachesHeld checked that it has every one asked
// for.
func (m sandboxMounts) updateMounts(removeMounts bool) *[]serverlessapi.VolumeMount {
	volumes := slices.DeleteFunc(slices.Clone(m.entries), isCacheMount)
	switch {
	case removeMounts:
		return &[]serverlessapi.VolumeMount{}
	case len(volumes) == 0:
		return nil
	}
	return &volumes
}

// cachePaths is the paths of the cache entries.
func (m sandboxMounts) cachePaths() []string {
	var out []string
	for _, entry := range m.entries {
		if isCacheMount(entry) {
			out = append(out, entry.MountPath)
		}
	}
	return out
}

// hasVolumes reports whether a Shared Volume is asked for, which needs Shared
// Volume access; caches do not.
func (m sandboxMounts) hasVolumes() bool {
	return slices.ContainsFunc(m.entries, func(entry serverlessapi.VolumeMount) bool { return !isCacheMount(entry) })
}

func isCacheMount(mount serverlessapi.VolumeMount) bool {
	return mount.Kind == serverlessapi.VolumeMountKindCache
}

// mountSource is a list of requested entries and what an error calls it: a
// flag, or the runware.yaml key a --from deploy read them from. paths holds
// cache paths, as --volume and the deprecated volumes key take them; otherwise
// the values are --mount specs.
type mountSource struct {
	label string
	paths bool
	specs []string
}

// buildSandboxPaths turns --volume and --mount flags into the request's mounts,
// rejecting anything the server would reject. A --volume path is a cache entry,
// the same as --mount kind=cache. Every entry shares one limit and one overlap
// check, as on the server: a Shared Volume mounted inside a cache, or over it,
// would leave no answer to which one owns the shared subtree. fromManifest adds
// the entries a --from deploy keeps from its runware.yaml, judged with the
// flags and named by their key.
//
// On an update the request carries only the Shared Volume entries; the caches
// were checked against the app's own (requestedCachesHeld), and an overlap with
// those is left to the server.
func buildSandboxPaths(volumePaths, mountSpecs []string, fromManifest ...mountSource) (sandboxMounts, error) {
	sources := append([]mountSource{
		{
			label: "--" + volumeFlag,
			paths: true,
			specs: volumePaths,
		},
		{
			label: "--" + mountFlag,
			specs: mountSpecs,
		},
	}, fromManifest...)
	total := 0
	for _, source := range sources {
		total += len(source.specs)
	}
	if total > maxVolumes {
		return sandboxMounts{}, fmt.Errorf("at most %d --volume and --mount entries together (got %d)", maxVolumes, total)
	}

	seen := make([]sandboxPath, 0, total)
	entries := make([]serverlessapi.VolumeMount, 0, total)
	for _, source := range sources {
		for _, raw := range source.specs {
			entry := serverlessapi.VolumeMount{
				Kind:      serverlessapi.VolumeMountKindCache,
				MountPath: raw,
			}
			if !source.paths {
				var err error
				if entry, err = parseMountSpec(raw); err != nil {
					return sandboxMounts{}, err
				}
			}
			clean, err := validateMountPath(source.label, raw, entry.MountPath, isCacheMount(entry), seen)
			if err != nil {
				return sandboxMounts{}, err
			}
			seen = append(seen, sandboxPath{
				flag:  source.label,
				raw:   raw,
				clean: clean,
				cache: isCacheMount(entry),
			})
			entry.MountPath = clean
			entries = append(entries, entry)
		}
	}
	return sandboxMounts{entries: entries}, nil
}

// The keys of the long --mount form, named as the API names the fields.
const (
	mountKeyKind      = "kind"
	mountKeyName      = "name"
	mountKeyMountPath = "mountPath"
	mountKeyReadOnly  = "readOnly"
)

// parseMountSpec reads one --mount value. The long form is comma-separated
// key=value pairs named as the API's fields: kind=volume,name=<volume>,
// mountPath=<path> or kind=cache,mountPath=<path>. The short form <volume>:<path>
// is a Shared Volume. Neither a Volume name nor a path may hold '=' or ',', so a
// value with '=' is the long form.
func parseMountSpec(raw string) (serverlessapi.VolumeMount, error) {
	if !strings.Contains(raw, "=") {
		return parseShortMountSpec(raw)
	}
	fields := make(map[string]string)
	for pair := range strings.SplitSeq(raw, ",") {
		key, value, ok := strings.Cut(pair, "=")
		switch {
		case !ok || key == "" || value == "":
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: want key=value pairs separated by commas, such as kind=cache,mountPath=/root/.cache", mountFlag, raw)
		case key != mountKeyKind && key != mountKeyName && key != mountKeyMountPath && key != mountKeyReadOnly:
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: unknown key %q; the keys are kind, name, mountPath and readOnly", mountFlag, raw, key)
		}
		if _, dup := fields[key]; dup {
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: %s is given twice", mountFlag, raw, key)
		}
		fields[key] = value
	}
	mountPath, ok := fields[mountKeyMountPath]
	if !ok {
		return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: mountPath is required", mountFlag, raw)
	}
	_, hasName := fields[mountKeyName]
	readOnly, hasReadOnly := fields[mountKeyReadOnly]
	switch kind := fields[mountKeyKind]; kind {
	case string(serverlessapi.VolumeMountKindCache):
		switch {
		case hasName:
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: a cache takes no name", mountFlag, raw)
		case hasReadOnly:
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: a cache is writable and takes no readOnly", mountFlag, raw)
		}
		return serverlessapi.VolumeMount{
			Kind:      serverlessapi.VolumeMountKindCache,
			MountPath: mountPath,
		}, nil
	case string(serverlessapi.VolumeMountKindVolume):
		name := fields[mountKeyName]
		if !hasName {
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: kind=volume needs name=<volume>", mountFlag, raw)
		}
		if err := checkVolumeName(raw, name); err != nil {
			return serverlessapi.VolumeMount{}, err
		}
		if hasReadOnly && readOnly != "true" {
			return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: a Shared Volume is always mounted read-only; readOnly can only be true", mountFlag, raw)
		}
		return serverlessapi.VolumeMount{
			Kind:      serverlessapi.VolumeMountKindVolume,
			Name:      name,
			MountPath: mountPath,
		}, nil
	case "":
		return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: kind is required, volume or cache", mountFlag, raw)
	default:
		return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: kind %q is not volume or cache", mountFlag, raw, kind)
	}
}

// parseShortMountSpec splits <volume>:<path>. A Volume name has no colon, so
// the first one separates the two.
func parseShortMountSpec(raw string) (serverlessapi.VolumeMount, error) {
	name, mountPath, ok := strings.Cut(raw, ":")
	if !ok || name == "" || mountPath == "" {
		return serverlessapi.VolumeMount{}, fmt.Errorf("--%s %q: want <volume>:<path>, such as model-weights:/models, or kind=cache,mountPath=<path>", mountFlag, raw)
	}
	if err := checkVolumeName(raw, name); err != nil {
		return serverlessapi.VolumeMount{}, err
	}
	return serverlessapi.VolumeMount{
		Kind:      serverlessapi.VolumeMountKindVolume,
		Name:      name,
		MountPath: mountPath,
	}, nil
}

func checkVolumeName(raw, name string) error {
	if !volumeNamePattern.MatchString(name) {
		return fmt.Errorf(
			"--%s %q: Volume name %q must be lowercase letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63 characters",
			mountFlag, raw, name)
	}
	return nil
}

// reservedSandboxPaths are the platform's own paths in the sandbox. The server
// refuses a --volume or --mount on one, under one or over one.
var reservedSandboxPaths = []string{
	"/data/liquid-components",
	"/data/liquid-large-data",
	"/var/run/secrets/runware/oidc",
}

// validateMountPath returns the cleaned mountPath, or an error naming the flag
// value and what is wrong with it. `seen` holds the already-accepted paths.
func validateMountPath(flag, raw, mountPath string, cache bool, seen []sandboxPath) (string, error) {
	// path.Clean, not filepath.Clean: this is a path inside the Linux sandbox
	// the app runs in, whatever the machine the CLI runs on.
	clean := path.Clean(mountPath)

	switch {
	case !path.IsAbs(clean):
		return "", fmt.Errorf("%s %q: must be an absolute path", flag, raw)
	case clean == "/":
		return "", fmt.Errorf("%s %q: must not be the root directory", flag, raw)
	case len(clean) > maxVolumeMountPathLen:
		return "", fmt.Errorf("%s %q: exceeds the %d character limit", flag, raw, maxVolumeMountPathLen)
	}

	for _, r := range clean {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || strings.ContainsRune(volumeMountPathExtra, r) {
			continue
		}
		return "", fmt.Errorf("%s %q: contains unsupported character %q", flag, raw, r)
	}

	for component := range strings.SplitSeq(strings.TrimPrefix(clean, "/"), "/") {
		if len(component) > maxVolumePathComponent {
			return "", fmt.Errorf("%s %q: path component exceeds %d bytes", flag, raw, maxVolumePathComponent)
		}
	}

	for _, reserved := range reservedSandboxPaths {
		if clean == reserved || strings.HasPrefix(clean, reserved+"/") || strings.HasPrefix(reserved, clean+"/") {
			return "", fmt.Errorf("%s %q: %s is reserved by the platform; use a path that neither is, contains nor is inside it", flag, raw, reserved)
		}
	}

	// Overlap, not just duplication: two entries where one contains the other
	// would bind the same subtree into the sandbox twice.
	for _, previous := range seen {
		same := previous.clean == clean
		if !same && !strings.HasPrefix(clean, previous.clean+"/") && !strings.HasPrefix(previous.clean, clean+"/") {
			continue
		}
		return "", pathConflictError(sandboxPath{
			flag:  flag,
			raw:   raw,
			clean: clean,
			cache: cache,
		}, previous, same)
	}
	return clean, nil
}

// pathConflictError names both entries and the fix. Two caches that nest are
// one cache declared twice; anything involving a Shared Volume needs its own
// path.
func pathConflictError(entry, previous sandboxPath, same bool) error {
	if entry.cache && previous.cache {
		if same {
			return fmt.Errorf("%s %q declares the same cache as %s %q", entry.flag, entry.raw, previous.flag, previous.raw)
		}
		return fmt.Errorf("%s %q overlaps the cache of %s %q; declare only the outer path", entry.flag, entry.raw, previous.flag, previous.raw)
	}
	relation := "overlaps"
	if same {
		relation = "uses the same path as"
	}
	return fmt.Errorf("%s %q %s %s %q; give the mount a path that neither contains nor is inside another --volume or --mount",
		entry.flag, entry.raw, relation, previous.flag, previous.raw)
}
