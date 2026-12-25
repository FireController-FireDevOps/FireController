package client_test

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHealthSettingsAcceptOrdinaryRetainedProjectIdentities(t *testing.T) {
	for _, id := range []string{"project_old", "older-project", "project_0123456789abcdef0123456789abcdef"} {
		request := client.ReplaceHealthSettingsRequest{OperationsHomeProjectID: id, Operators: []string{}}
		if !core.ValidRetainedProjectID(id) || !request.Valid() {
			t.Errorf("ordinary retained project %q should pass both project and client validation", id)
		}
	}
}
