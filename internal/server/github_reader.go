package server

import (
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// GitHubReader uses the explicitly selected repository credential file.
// An empty selection permits public reads. It performs no provider request,
// executable discovery or credential lookup outside that one file.
func GitHubReader(tokenFile string) (*reviewprovider.GitHub, error) {
	token, err := loadGitHubCredential(tokenFile)
	if err != nil {
		return nil, err
	}
	reader, err := reviewprovider.NewGitHub(token)
	if err != nil {
		return nil, core.Fail("configuration_invalid", "The GitHub reader configuration is invalid.", 500)
	}
	reader.SetQuotaTelemetry(reviewprovider.NewGitHubQuota())
	return reader, nil
}
