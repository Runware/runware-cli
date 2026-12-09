package put

import "github.com/runware/runware-cli/internal/config"

// Help text of volumes put: additive uploads; volumes rm removes files.
const (
	HelpShort = "Upload files and directories to a Volume"

	HelpLong = `Upload local files and directories to a Volume, which must already exist:
create it first with 'volumes create'. Uploads are additive: each
file adds or replaces the file at its path, and other files stay; to remove
files, use 'volumes rm'. A directory's files keep their relative paths, under
--to when given. If put is interrupted, run the same command again to resume.

put checks the key pair it encrypts for against your organization. It looks up
the organization the API key belongs to, unless your organization id from the
Runware console is set in ` + config.OrganizationFromEnvVar + ` or in the top-level line
"organization: <id>" of ~/.runware/config.yaml.`

	HelpExample = `  runware serverless volumes put model-weights ./weights`
)
