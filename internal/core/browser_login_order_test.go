package core

import "testing"

func TestBrowserSignInOrderUsesInitialSignedSubsecond(t *testing.T) {
	older := browserCookieCandidate{id: "a", claims: browserSessionClaims{ExpiresAt: 100, SignInSubsecond: 15}}
	newer := browserCookieCandidate{id: "b", claims: browserSessionClaims{ExpiresAt: 100, SignInSubsecond: 25}}
	if compareBrowserCookieCandidates(newer, older) >= 0 || browserLoginOrderAmbiguous(newer.claims, older.claims) {
		t.Fatal("the newer verified sign-in must sort first, independent of session ID")
	}
}
