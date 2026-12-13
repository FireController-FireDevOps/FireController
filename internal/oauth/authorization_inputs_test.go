package oauth

import "testing"

func TestCanonicalAuthorizationInputsAcceptOrdinaryClients(t *testing.T) {
	for _, callback := range [][2]string{
		{"https://client.example/return", "https://client.example/return"},
		{"http://localhost/return", "http://localhost:6000/return"},
		{"http://127.0.0.1:5555/callback", "http://127.0.0.1:6000/callback"},
		{"http://[::1]:5555/return%20here?mode=fixture", "http://[::1]:6000/return%20here?mode=fixture"},
	} {
		if !matchRedirect([]string{callback[0]}, callback[1]) {
			t.Errorf("valid callback did not preserve its port-only allowance: %s", callback[1])
		}
	}
	if !validS256Challenge(challenge()) {
		t.Fatal("existing canonical S256 fixture challenge was refused")
	}
}
