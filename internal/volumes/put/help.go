package put

import "github.com/runware/runware-cli/internal/config"

// Help text of volumes put: additive uploads, and no promise to delete.
const (
	HelpShort = "Upload files and directories to a Volume"

	HelpLong = `Upload local files and directories to a Volume. Uploads are additive: each
file adds or replaces the file at its path, and other files stay. A directory's
files keep their relative paths, under --to when given. If put is interrupted,
run the same command again to resume.

put needs your organization id from the Runware console: set
` + config.OrganizationFromEnvVar + ` or add the top-level line "organization: <id>" to
~/.runware/config.yaml.`

	HelpExample = `  runware serverless volumes put model-weights ./weights`
)
