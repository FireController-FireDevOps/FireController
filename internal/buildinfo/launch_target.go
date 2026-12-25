package buildinfo

import (
	fileinfo "debug/buildinfo"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
)

// Source identifies local executable bytes, not an update service or authority.
type Source struct {
	Revision string
	State    string
}

// LaunchTarget reads the current target of the absolute invocation path. A
// managed current/bin launcher can therefore reveal an updated installation
// while Current still identifies the older executable actually running.
func LaunchTarget() (Source, bool) {
	return launchTarget(os.Args[0], fileinfo.Read)
}

func launchTarget(path string, read func(io.ReaderAt) (*debug.BuildInfo, error)) (Source, bool) {
	name := strings.TrimSuffix(filepath.Base(path), ".exe")
	if !filepath.IsAbs(path) || name != "fc" && name != "fcmcp" {
		return Source{}, false
	}
	// Reject obvious nonregular paths before opening, then validate the opened
	// descriptor itself before reading metadata. Stable launch links still work.
	pre, err := os.Stat(path)
	if err != nil || !pre.Mode().IsRegular() {
		return Source{}, false
	}
	file, err := openLaunchTarget(path)
	if err != nil {
		return Source{}, false
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() < 1 || stat.Size() > 256<<20 || runtime.GOOS != "windows" && stat.Mode().Perm()&0111 == 0 {
		return Source{}, false
	}
	info, err := read(io.NewSectionReader(file, 0, stat.Size()))
	if err != nil || info == nil || info.Path != "github.com/FireController-FireDevOps/FireController/cmd/"+name {
		return Source{}, false
	}
	revision, state := source(info.Settings)
	if revision == "unknown" {
		return Source{}, false
	}
	return Source{Revision: revision, State: state}, true
}
