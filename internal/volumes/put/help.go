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

Hashing reports its average in bytes per second (for example, MiB/s).
During upload, stderr shows confirmed bytes and recent rates in Mbit/s
over up to 10 seconds.
When the upload sockets' source addresses identify one local interface, its
TX rate includes all traffic on that interface, not just this upload.
It can differ from the outgoing interface under custom routing. The rate is
omitted for proxies or when the source interface is ambiguous or unavailable.
On narrow terminals, the upload rate and ETA take priority.
The separate sending rate estimates TCP delivery for this upload, including
retries. ETA uses only that estimate and can lag when acknowledgements are
delayed. When a request uses a proxy or its socket cannot be measured, the
queue rate shows bytes handed to the transport and no ETA is shown. The final
average counts only bytes confirmed in this invocation, even if the upload
is interrupted.

put checks that the key pair it encrypts for belongs to the organization the
API key belongs to, which it looks up: no setting is needed. To skip the
lookup, set ` + config.OrganizationFromEnvVar + ` or the top-level line
"organization: <id>" of ~/.runware/config.yaml to your organization id from
the Runware dashboard.`

	HelpExample = `  runware serverless volumes put model-weights ./weights`
)
