package keypair

// ProductionKeyCount is the number of verification keys this release ships for the
// production host. It exists for the tests of package keypair_test.
func ProductionKeyCount() int {
	return len(verificationKeys[productionHost])
}
