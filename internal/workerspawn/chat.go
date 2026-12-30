package workerspawn

import (
	"fmt"
	"strings"
)

// ChatIDPlaceholder marks where the host launcher writes the real ID of the
// Codex chat it opened, before it sends the first message.
const ChatIDPlaceholder = "FIRECONTROLLER_LAUNCHED_CHAT_ID"

// ChatIDCommand prints the running chat's own ID in that chat's shell.
func ChatIDCommand(kind string) string {
	if kind == "claude" {
		return `echo "$CLAUDE_CODE_SESSION_ID"`
	}
	return `echo "$CODEX_THREAD_ID"`
}

// WakeTargetProblem explains a codex or claude wake target that is not a real
// chat ID. Both runtimes use UUIDs; an agent that copies a variable name or a
// placeholder would otherwise never be woken.
func WakeTargetProblem(kind, target string) string {
	if kind != "codex" && kind != "claude" || ValidChatID(target) {
		return ""
	}
	return fmt.Sprintf("The wake target must be this chat's real ID, not a variable name or placeholder. Run %s in this chat's shell and send the value it prints.", ChatIDCommand(kind))
}

// ValidChatID checks the native UUID format shared by wake registration and launch results.
func ValidChatID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if r != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
