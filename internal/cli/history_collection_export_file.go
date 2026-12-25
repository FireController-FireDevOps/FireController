package cli

import (
	"os"

	"github.com/FireController-FireDevOps/FireController/internal/privateartifact"
)

func createHistoryExportFile(dir string) (*os.File, error) {
	return privateartifact.Create(dir, ".fc-history-")
}

func createPrivatePublicationFile(dir string) (*os.File, error) {
	return privateartifact.Create(dir, ".fc-publication-")
}
