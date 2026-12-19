package core

// WakeHelperManagesChatArchive reports whether the host wake helper handles
// archive and restore for an enrolled wake location.
func WakeHelperManagesChatArchive(kind string, hostWake bool) bool {
	return hostWake && kind == "codex"
}
