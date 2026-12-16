package cli

import (
	"os"

	"github.com/benhook1013/FireController/internal/privateartifact"
)

func createHistoryExportFile(dir string) (*os.File, error) {
	return privateartifact.Create(dir, ".fc-history-")
}

func createPrivatePublicationFile(dir string) (*os.File, error) {
	return privateartifact.Create(dir, ".fc-publication-")
}
