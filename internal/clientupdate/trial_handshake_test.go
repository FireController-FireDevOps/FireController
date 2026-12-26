//go:build unix

package clientupdate

import (
	"context"
	"strings"
	"testing"
	"time"
)

const trialInitializeFixture = `read -r request && printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"VERSION","capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}}'`
const trialInitializedFixture = `read -r initialized && test "$initialized" = '{"jsonrpc":"2.0","method":"notifications/initialized"}'`
const trialPingFixture = `read -r ping && test "$ping" = '{"jsonrpc":"2.0","id":2,"method":"ping"}'`
const trialPongFixture = `printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}'`

func successfulTrialHandshake(version string) string {
	return strings.ReplaceAll(trialInitializeFixture, "VERSION", version) + " && " +
		trialInitializedFixture + " && " + trialPingFixture + " && " + trialPongFixture
}

func TestTrialHandshakeNegotiatesSupportedLegacyVersionsAndPings(t *testing.T) {
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := tryHandshake(ctx, "sh", []string{"-c", successfulTrialHandshake(version)}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTrialHandshakeRejectsMalformedNegotiationAndDeadLifecycle(t *testing.T) {
	init := strings.ReplaceAll(trialInitializeFixture, "VERSION", "2025-06-18")
	initialized := init + " && " + trialInitializedFixture
	ping := initialized + " && " + trialPingFixture
	for name, script := range map[string]string{
		"unknown-version":               successfulTrialHandshake("9999-01-01"),
		"new-protocol-with-legacy-init": successfulTrialHandshake("2026-07-28"),
		"missing-version":               successfulTrialHandshake(""),
		"duplicate-version":             strings.Replace(successfulTrialHandshake("2025-06-18"), `"protocolVersion":"2025-06-18"`, `"protocolVersion":"wrong","protocolVersion":"2025-06-18"`, 1),
		"exits-after-initialize":        init,
		"exits-after-initialized":       initialized,
		"exits-after-ping":              ping,
		"crashes-after-ping":            ping + " && exit 7",
		"wrong-ping-id":                 ping + " && " + strings.Replace(trialPongFixture, `"id":2`, `"id":1`, 1),
		"null-ping-result":              ping + " && " + strings.Replace(trialPongFixture, `"result":{}`, `"result":null`, 1),
		"ping-error":                    ping + ` && printf '%s\n' '{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"fixture"}}'`,
		"crashes-after-valid-pong":      ping + " && " + trialPongFixture + " && exit 7",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := tryHandshake(ctx, "sh", []string{"-c", script}); err == nil || ctx.Err() != nil {
				t.Fatalf("expected prompt handshake refusal: err=%v ctx=%v", err, ctx.Err())
			}
		})
	}
}
