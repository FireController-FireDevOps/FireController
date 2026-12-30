package client

import "testing"

func TestReviewReceiptWireSizeScope(t *testing.T) {
	const plain = `{"id":"receipt-example","state":"queued","revision":1}`
	const sized = `{"id":"receipt-example","state":"queued","revision":1,"review_size":{"pull_number":7,"message":"Example assessment"}}`
	const nullSize = `{"id":"receipt-example","state":"queued","revision":1,"review_size":null}`
	want := ReviewRequestReceipt{ID: "receipt-example", State: "queued", Revision: 1}
	for _, tc := range []struct {
		name string
		data string
		ok   bool
	}{
		{"plain", plain, true},
		{"sized", sized, false},
		{"null size", nullSize, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result ReviewRequestReceipt
			err := decodeReviewReceiptWithoutSize([]byte(tc.data), &result)
			if (err == nil) != tc.ok || tc.ok && result != want {
				t.Fatalf("review decoder: result=%+v err=%v", result, err)
			}
			var wire reviewRequestReceiptWithoutSize
			err = decodeResponse([]byte(tc.data), &wire)
			if (err == nil) != tc.ok || tc.ok && wire.receipt() != want {
				t.Fatalf("generic decoder: result=%+v err=%v", wire, err)
			}
		})
	}
	var requested ReviewRequestReceipt
	if err := decodeReviewResponse([]byte(sized), &requested); err != nil || requested.ReviewSize == nil || requested.ReviewSize.PullNumber != 7 || requested.ReviewSize.Message != "Example assessment" {
		t.Fatalf("request receipt lost its review size: result=%+v err=%v", requested, err)
	}
}
