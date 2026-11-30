package keypair_test

import (
	"io"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/runware/runware-cli/internal/cmd/serverless"
	"github.com/runware/runware-cli/internal/volumes/keypair"
)

// TestVisibleVolumesNeedProductionKeys: a release without production verification keys
// refuses every statement from the production API, so the volumes commands may be visible
// only in a release that ships those keys. Unhiding them first fails here, in CI and in the
// release job, rather than in front of users.
func TestVisibleVolumesNeedProductionKeys(t *testing.T) {
	root := serverless.NewCmd(log.New(io.Discard))
	volumes, _, err := root.Find([]string{"volumes"})
	if err != nil || volumes == root {
		t.Fatalf("no volumes command under serverless: %v", err)
	}
	if !volumes.Hidden && keypair.ProductionKeyCount() == 0 {
		t.Fatal("the volumes commands are visible, but this release ships no production verification keys: add them to verificationkeys.go first")
	}
}
