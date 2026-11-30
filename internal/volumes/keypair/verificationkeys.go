package keypair

// This file holds what a released CLI trusts for key-pair statements: the
// production API host and the verification keys it ships for each platform.
// .github/CODEOWNERS requires a maintainer's review of every change to it.

const productionHost = "api.serverless.runware.ai"

// verificationKeys maps a platform's serverless API host to the PEM public keys of its
// statement signing key, by key version (current and next). The production set stays empty
// until its key is published, and TestVisibleVolumesNeedProductionKeys keeps the volumes
// commands hidden until then. Before adding a production key, also check the upload host
// rule at platformDomain (uploadhost.go).
var verificationKeys = map[string]map[uint32]string{
	productionHost: {},
}
