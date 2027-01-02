package reviewworkspace

import "testing"

func TestBinaryContentEvidenceDistinguishesOrdinaryTextAndBinary(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"empty", []byte{}, false},
		{"ordinary source", []byte("package fixture\n"), false},
		{"ordinary unicode", []byte("Kia ora, tēnā koe\n"), false},
		{"binary image header", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := binaryContentEvidence(tc.data); got != tc.want {
				t.Fatalf("binary content = %v, want %v", got, tc.want)
			}
		})
	}
}
