package cli

type localHelpResponse struct {
	Usage         string   `json:"usage"`
	Binding       string   `json:"binding"`
	CommandGroups []string `json:"command_groups"`
	Documentation []string `json:"documentation"`
}

func localHelp() localHelpResponse {
	return localHelpResponse{
		Usage:         "<bound launcher> <command> [arguments]",
		Binding:       "Help requires no profile, credential, input file or network. Service commands use the explicit selected binding.",
		CommandGroups: []string{"version", "context", "doctor", "jobs help", "inbox help", "notes help", "workers help", "roles help", "projects help", "credentials help", "reviews help", "health help", "map help", "import help", "search help"},
		Documentation: []string{"docs/development.md", "docs/agent-client.md", "docs/local-api.md"},
	}
}
