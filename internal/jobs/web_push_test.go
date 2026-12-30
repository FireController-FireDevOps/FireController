package jobs

import (
	"crypto/ecdh"
	"encoding/base64"
	"testing"
)

// The worked example in RFC 8291, section 5.
func TestEncryptPushMatchesTheStandardExample(t *testing.T) {
	decode := func(s string) []byte {
		raw, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	sender, err := ecdh.P256().NewPrivateKey(decode("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	browser, auth, err := pushKeys("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg")
	if err != nil {
		t.Fatal(err)
	}
	body, err := encryptPush([]byte("When I grow up, I want to be a watermelon"), browser, auth, sender, decode("DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := base64.RawURLEncoding.EncodeToString(body); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestPushGoesOnlyToApple(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://web.push.apple.com/QOabc":        true,
		"http://web.push.apple.com/QOabc":         false,
		"https://push.apple.com.example.org/a":    false,
		"https://example.org/.push.apple.com":     false,
		"https://a@web.push.apple.com/b":          false,
		"https://web.push.apple.com:8443/b":       false,
		"https://127.0.0.1/a":                     false,
		"https://fcm.googleapis.com/fcm/send/abc": false,
	} {
		if validPushEndpoint(endpoint) != want {
			t.Errorf("%s: want %t", endpoint, want)
		}
	}
}
