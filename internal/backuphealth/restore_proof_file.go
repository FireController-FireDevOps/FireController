package backuphealth

import "github.com/benhook1013/FireController/internal/strictjson"

// ReadRestoreProof reads one explicitly selected bounded private report.
// It never discovers reports or reads archive members.
func ReadRestoreProof(path string) (RestoreProof, error) {
	var proof RestoreProof
	body, err := readPrivate(path)
	if err != nil || strictjson.Decode(body, &proof) != nil || !proof.Valid() {
		return RestoreProof{}, ErrInvalid
	}
	return proof, nil
}
