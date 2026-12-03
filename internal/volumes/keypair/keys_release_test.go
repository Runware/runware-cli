//go:build !volumesdevkeys

package keypair

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/runware/runware-cli/internal/config"
)

// TestReleaseBuildIgnoresTheStatementKeyEnv: a build without the volumesdevkeys tag never
// reads StatementKeyEnv, so a host other than production gets only its shipped keys, and a
// host with none refuses every statement without naming the variable.
func TestReleaseBuildIgnoresTheStatementKeyEnv(t *testing.T) {
	shipped, injected := newReleaseKey(t), newReleaseKey(t)
	table := map[string]map[uint32]string{
		productionHost: {},
		testOtherHost: {
			testVersion: pemOf(t, &shipped.PublicKey),
		},
	}
	getenv := func(string) string {
		t.Errorf("a release build read %s", StatementKeyEnv)
		return fmt.Sprintf("%d:%s", testNextVersion, derOf(t, &injected.PublicKey))
	}
	keys, err := verifierKeys(table, "https://"+testOtherHost, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || !keys[testVersion].Equal(&shipped.PublicKey) {
		t.Fatal("the host did not get exactly its shipped key")
	}
	for _, base := range []string{
		"https://" + testHost,
		"http://localhost:8080",
	} {
		if keys, err := verifierKeys(table, base, getenv); err != nil || len(keys) != 0 {
			t.Fatalf("%s: got %d keys, error %v", base, len(keys), err)
		}
	}

	t.Setenv(StatementKeyEnv, fmt.Sprintf("%d:%s", testVersion, derOf(t, &injected.PublicKey)))
	v, err := NewVerifier("https://"+testHost, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(v.keys) != 0 {
		t.Fatal("a release build took a key from the environment")
	}
	_, err = v.Verify([]byte("statement"), []byte("signature"), [16]byte{})
	if err == nil || strings.Contains(err.Error(), StatementKeyEnv) {
		t.Fatalf("error = %v, want a refusal that does not name %s", err, StatementKeyEnv)
	}
}

// TestReleaseBuildTrustsOnlyTheShippedProductionKeys: a release build gives the production
// host exactly the pinned production keys, even with StatementKeyEnv set, and refuses a
// statement of a version it does not ship and one that another key signed as version 1.
func TestReleaseBuildTrustsOnlyTheShippedProductionKeys(t *testing.T) {
	injected := newReleaseKey(t)
	t.Setenv(StatementKeyEnv, fmt.Sprintf("%d:%s,3:%s", testVersion, derOf(t, &injected.PublicKey), derOf(t, &injected.PublicKey)))
	dir := t.TempDir()
	verifier, err := NewVerifier(config.DefaultServerlessBaseURL, dir)
	if err != nil {
		t.Fatal(err)
	}
	requireProductionKeys(t, verifier.keys)
	for version, want := range map[uint32]string{
		testVersion: badSignature,
		3:           "unknown signing key version 3",
	} {
		spec, raw, signature := currentStatement(t, version, injected)
		_, err := verifier.Verify(raw, signature, spec.org)
		if !errors.Is(err, ErrStatement) || !strings.Contains(err.Error(), want) {
			t.Errorf("version %d: error = %v, want ErrStatement saying %q", version, err, want)
		}
	}
	if marks := readMarks(t, dir); marks != nil {
		t.Fatalf("a refused statement recorded %v", marks)
	}
}

// TestReleaseBuildVerifiesAProductionStatement: a release build accepts a statement for the
// production host signed by the key shipped as version 1, and records it under that host.
// No test holds the production signing key, so a test key takes version 1's place in the
// table; TestProductionKeysArePinned covers the shipped key itself.
func TestReleaseBuildVerifiesAProductionStatement(t *testing.T) {
	t.Setenv(StatementKeyEnv, fmt.Sprintf("%d:%s", testVersion, derOf(t, &newReleaseKey(t).PublicKey)))
	original := verificationKeys
	t.Cleanup(func() { verificationKeys = original })
	signer := newReleaseKey(t)
	verificationKeys = map[string]map[uint32]string{
		productionHost: {
			testVersion:     pemOf(t, &signer.PublicKey),
			testNextVersion: original[productionHost][testNextVersion],
		},
	}
	dir := t.TempDir()
	verifier, err := NewVerifier(config.DefaultServerlessBaseURL, dir)
	if err != nil {
		t.Fatal(err)
	}
	spec, raw, signature := currentStatement(t, testVersion, signer)
	st, err := verifier.Verify(raw, signature, spec.org)
	if err != nil {
		t.Fatal(err)
	}
	if st.SigningKeyVersion != testVersion {
		t.Fatalf("accepted signing key version %d, want %d", st.SigningKeyVersion, testVersion)
	}
	if mark := readMarks(t, dir)[markKey(productionHost, spec.org)]; mark != spec.sequence {
		t.Fatalf("recorded sequence = %d under %s, want %d", mark, productionHost, spec.sequence)
	}
}
