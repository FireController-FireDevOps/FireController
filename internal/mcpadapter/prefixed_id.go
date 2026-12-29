package mcpadapter

func prefixedID(prefix string) map[string]any {
	return map[string]any{"type": "string", "minLength": len(prefix) + 32, "maxLength": len(prefix) + 32, "pattern": "^" + prefix + "[a-f0-9]{32}$"}
}
