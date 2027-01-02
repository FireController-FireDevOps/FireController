package reviewworkspace

import (
	"errors"
	"io"
	"testing"
)

func TestVerifyPinnedPatchDigestUsesOnlyExactRetainedDigest(t *testing.T) {
	ordinaryError := errors.New("ordinary failure")
	for _, tc := range []struct {
		name         string
		current      string
		currentErr   error
		bound        bool
		legacy       string
		legacyErr    error
		want         error
		legacyCalled bool
	}{
		{"current exact", "saved", nil, false, "", nil, nil, false},
		{"existing legacy match", "current", nil, false, "saved", nil, nil, true},
		{"bounded current, exact legacy", "", errVerification, true, "saved", nil, nil, true},
		{"bounded current, different legacy", "", errVerification, true, "different", nil, errVerification, true},
		{"bounded current, failed legacy", "", errVerification, true, "", ordinaryError, ordinaryError, true},
		{"other current failure", "", ordinaryError, false, "saved", nil, ordinaryError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := verifyPinnedPatchDigest("saved",
				func() (string, error, patchOutputReceipt) {
					return tc.current, tc.currentErr, patchOutputReceipt{stdoutBound: tc.bound}
				}, func() (string, error) {
					called = true
					return tc.legacy, tc.legacyErr
				})
			if !errors.Is(err, tc.want) || called != tc.legacyCalled {
				t.Fatalf("unexpected verification result: err=%v legacy=%v", err, called)
			}
		})
	}
}

func TestBoundedWriterMarksOnlyItsOwnOutputBound(t *testing.T) {
	cancelled := false
	writer := &boundedWriter{writer: io.Discard, remaining: 2, cancel: func() { cancelled = true }}
	if _, err := writer.Write([]byte("a")); err != nil || writer.exceeded || cancelled {
		t.Fatal("ordinary small write marked an output bound")
	}
	if _, err := writer.Write([]byte("bc")); err == nil || !writer.exceeded || !cancelled {
		t.Fatal("the writer did not identify its own bound")
	}
}
