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

Progress on stderr shows confirmed bytes and recent rates in Mbit/s over up to
10 seconds. When the upload socket identifies one local interface, its TX rate
includes all traffic on that interface, not just this upload. This rate is
omitted for proxies or when the interface cannot be identified or measured.
The separate sending rate estimates TCP delivery for this upload, including
retries. ETA uses only that estimate and can lag when acknowledgements are
delayed. If socket measurements are unavailable, the queue rate shows bytes
handed to the transport and no ETA is shown. The final average counts only
bytes confirmed in this invocation, even if the upload is interrupted.

put checks the key pair it encrypts for against your organization. It looks up
the organization the API key belongs to, unless your organization id from the
Runware console is set in ` + config.OrganizationFromEnvVar + ` or in the top-level line
"organization: <id>" of ~/.runware/config.yaml.`

	HelpExample = `  runware serverless volumes put model-weights ./weights`
)
