//go:build !windows

package cli

import "os"

func createHistoryExportFile(dir string) (*os.File, error) {
	file, err := os.CreateTemp(dir, ".fc-history-*")
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	return file, nil
}
