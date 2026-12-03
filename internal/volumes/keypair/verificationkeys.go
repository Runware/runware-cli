package keypair

// This file holds what a released CLI trusts for key-pair statements: the
// production API host and the verification keys it ships for each platform.
// .github/CODEOWNERS requires a maintainer's review of every change to it.

const productionHost = "api.serverless.runware.ai"

// verificationKeys maps a platform's serverless API host to the PEM public keys of its
// statement signing key, by key version (current and next). Each key is the PEM of a P-256
// SubjectPublicKeyInfo. TestProductionKeysArePinned pins the SHA-256 of each production
// key's DER to its version, so a change here must change that test too. Before changing a
// production key, also check the upload host rule at platformDomain (uploadhost.go).
var verificationKeys = map[string]map[uint32]string{
	productionHost: {
		1: `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEo+oGDmKjH7d40+EZab60P8qgjWeU
z4kYHiu9uuD3u/jjmD9zMWcFnbJYbjIHOqALwKDMuSyP5KNUHrs9RTMMQQ==
-----END PUBLIC KEY-----
`,
		2: `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE204MbV/LjV8VGOSIU5M4px9/TYSz
cEI7dCoGo1lLMEz3/kXkegz3PaldNcsLlsXSH2FHJPo/E4J7bfaeZETAZQ==
-----END PUBLIC KEY-----
`,
	},
}
