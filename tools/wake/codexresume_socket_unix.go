//go:build unix

package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var errUnverifiedCodexSocket = errors.New("Codex control alias does not identify the private managed daemon socket")

func resolveManagedCodexSocket(alias string, aliasInfo os.FileInfo) (string, error) {
	// Codex's shared_daemon_socket_directory ignores HOME, CODEX_HOME and
	// TMPDIR. Canonicalize /tmp the way the daemon does (Darwin: /private/tmp).
	tmp, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		return "", errUnverifiedCodexSocket
	}
	privateDir := filepath.Join(tmp, fmt.Sprintf("codex-daemon-%d", os.Geteuid()))
	return verifyManagedCodexSocket(alias, aliasInfo, privateDir)
}

func verifyManagedCodexSocket(alias string, aliasInfo os.FileInfo, privateDir string) (string, error) {
	const name = "app-server-control.sock"
	if filepath.Base(alias) != name || filepath.Base(filepath.Dir(alias)) != "app-server-control" ||
		aliasInfo.Mode()&os.ModeSymlink == 0 || !wakeSocketOwnedBy(aliasInfo, os.Geteuid()) {
		return "", errUnverifiedCodexSocket
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(alias))
	if err != nil {
		return "", errUnverifiedCodexSocket
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", errUnverifiedCodexSocket
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil || !parentInfo.IsDir() ||
		(!wakeSocketOwnedBy(parentInfo, os.Geteuid()) && !wakeSocketOwnedBy(parentInfo, 0)) ||
		(parentInfo.Mode().Perm()&0022 != 0 && parentInfo.Mode()&os.ModeSticky == 0) {
		return "", errUnverifiedCodexSocket
	}
	canonicalAlias := filepath.Join(parent, name)
	currentAlias, err := os.Lstat(canonicalAlias)
	if err != nil || !os.SameFile(aliasInfo, currentAlias) {
		return "", errUnverifiedCodexSocket
	}
	// Codex's protected_socket_path hashes the canonical alias parent and
	// the advertised basename. Do not follow an arbitrary symlink chain.
	digest := sha256.Sum256([]byte(canonicalAlias))
	expected := filepath.Join(privateDir, fmt.Sprintf("%x", digest))
	target, err := os.Readlink(canonicalAlias)
	if err != nil || target != expected {
		return "", errUnverifiedCodexSocket
	}
	dirInfo, err := os.Lstat(privateDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode().Perm() != 0700 || !wakeSocketOwnedBy(dirInfo, os.Geteuid()) {
		return "", errUnverifiedCodexSocket
	}
	socketInfo, err := os.Lstat(expected)
	if errors.Is(err, os.ErrNotExist) {
		return "", errManagedCodexSocketAbsent
	}
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 ||
		socketInfo.Mode().Perm() != 0600 || !wakeSocketOwnedBy(socketInfo, os.Geteuid()) {
		return "", errUnverifiedCodexSocket
	}
	return expected, nil
}

func wakeSocketOwnedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && uint64(stat.Uid) == uint64(uid)
}
