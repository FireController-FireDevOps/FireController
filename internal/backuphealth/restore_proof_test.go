package backuphealth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadRestoreProofProducerFixture(t *testing.T) {
	body, err := os.ReadFile("testdata/restore-proof-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "restore-proof.json")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	proof, err := ReadRestoreProof(path)
	if err != nil {
		t.Fatal(err)
	}
	custody, _ := timestamp(proof.CustodyAcquiredAt)
	deadline, _ := timestamp(proof.AttemptDeadlineAt)
	if deadline.Sub(custody) != 2*time.Hour || proof.State != "succeeded" || proof.CompletedAt != proof.LastSuccessAt {
		t.Fatalf("unexpected producer result: %+v", proof)
	}
}
