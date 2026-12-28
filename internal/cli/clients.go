package cli

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

// clientsInvocation manages this machine's installed client programs:
//
//	clients status [--root DIR]
//	clients update [--create] [--root DIR]
//	clients update --bundle FILE --sha256 HEX --source REVISION [--create] [--defer-prune] [--root DIR]
//	clients prune --source REVISION [--root DIR]
//	clients auto-update on|off [--root DIR]
type clientsInvocation struct {
	operation, root string
	bundle          clientupdate.LocalBundle
	create, enable  bool
}

func parseClients(operation string, args []string) (*clientsInvocation, bool) {
	in := &clientsInvocation{operation: operation}
	values := map[string]*string{"--root": &in.root}
	switch operation {
	case "status":
	case "prune":
		values["--source"] = &in.bundle.SourceRevision
	case "update":
		values["--bundle"], values["--sha256"], values["--source"] = &in.bundle.Archive, &in.bundle.SHA256, &in.bundle.SourceRevision
	case "auto-update":
		if len(args) == 0 {
			return nil, false
		}
		choice := args[0]
		if choice != "on" && choice != "off" {
			return nil, false
		}
		in.enable, args = choice == "on", args[1:]
	default:
		return nil, false
	}
	for i := 0; i < len(args); i++ {
		if operation == "update" && args[i] == "--create" && !in.create {
			in.create = true
			continue
		}
		if operation == "update" && args[i] == "--defer-prune" && !in.bundle.DeferPrune {
			in.bundle.DeferPrune = true
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		target := values[flag]
		if target == nil || *target != "" {
			return nil, false
		}
		if !assigned {
			i++
			if i >= len(args) {
				return nil, false
			}
			value = args[i]
		}
		if !validSetupText(value) || strings.HasPrefix(value, "--") {
			return nil, false
		}
		*target = value
	}
	local := in.bundle.Archive != ""
	if in.root != "" && !filepath.IsAbs(in.root) {
		return nil, false
	}
	if operation == "prune" {
		return in, in.bundle.SourceRevision != ""
	}
	if local != (in.bundle.SHA256 != "") || local != (in.bundle.SourceRevision != "") || in.bundle.DeferPrune && (!local || in.create) {
		return nil, false
	}
	return in, true
}

// executeClients needs a profile only to reach a service: to update from it,
// or to choose the one automatic updates follow.
func executeClients(ctx context.Context, call invocation, env map[string]string, stdout, stderr io.Writer) int {
	in := call.clients
	var installation clientupdate.Installation
	var err error
	if in.operation == "status" && in.root != "" {
		// Local status reads the supplied installation root, not the
		// account's launcher directories. No home lookup is necessary.
		installation.Root = in.root
	} else {
		installation, _, err = clientupdate.Locate()
		if err != nil {
			return reportClients(ctx, stderr, err)
		}
		if in.root != "" {
			installation.Root = in.root
		}
	}
	var binding *clientupdate.Binding
	if in.operation == "auto-update" && in.enable || in.operation == "update" && in.bundle.Archive == "" {
		// Follow the saved binding only when this invocation has no profile
		// selection. An explicit profiles file or process-level FC_PROFILE
		// must not silently select the saved file instead.
		if in.operation == "update" && !call.hasProfile && !call.hasProfilesFile && env["FC_PROFILE"] == "" {
			if binding, err = installation.AutoUpdate(); err != nil {
				return reportClients(ctx, stderr, err)
			}
		}
		if binding == nil {
			var code int
			if binding, code = selectedClientsBinding(call, env, stderr); binding == nil {
				return code
			}
		}
	}
	switch in.operation {
	case "prune":
		result, err := installation.Prune(ctx, in.bundle.SourceRevision)
		if err != nil {
			return reportClients(ctx, stderr, err)
		}
		return emit(stdout, stderr, result)
	case "update":
		var result clientupdate.Result
		if in.bundle.Archive != "" {
			result, err = installation.Install(ctx, in.bundle, in.create)
		} else {
			result, err = installation.Update(ctx, *binding, in.create)
		}
		if err != nil {
			return reportClientsUpdate(ctx, stderr, result, err)
		}
		return emit(stdout, stderr, result)
	case "auto-update":
		if err := ctx.Err(); err != nil {
			return reportClients(ctx, stderr, err)
		}
		if err := installation.SetAutoUpdate(binding); err != nil {
			return reportClients(ctx, stderr, err)
		}
	}
	status, err := installation.StatusContext(ctx)
	if err != nil {
		if in.operation == "auto-update" {
			// SetAutoUpdate has already returned success. The full status read
			// can fail independently and must not erase that saved setting.
			return reportClientsAutoUpdateStatus(ctx, stderr, in.enable, err)
		}
		return reportClients(ctx, stderr, err)
	}
	return emit(stdout, stderr, status)
}

func selectedClientsBinding(call invocation, env map[string]string, stderr io.Writer) (*clientupdate.Binding, int) {
	name, file := call.profile, call.profilesFile
	if !call.hasProfile {
		name = env["FC_PROFILE"]
	}
	if name == "" || name != strings.TrimSpace(name) {
		return nil, report(stderr, ExitConfig, "profile_required", "A profile name is required without surrounding whitespace.", "Set --profile NAME or FC_PROFILE.")
	}
	if !call.hasProfilesFile {
		directory := profile.ConfigDirectory(env)
		if directory == "" || !filepath.IsAbs(directory) {
			return nil, report(stderr, ExitConfig, "config_directory_unavailable", "The user configuration directory could not be determined.", "Provide --profiles-file PATH or configure the user environment.")
		}
		file = filepath.Join(directory, "firecontroller", "profiles.json")
	}
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, report(stderr, ExitConfig, "profiles_invalid_path", "The profiles file path could not be resolved.", "Provide an absolute --profiles-file PATH.")
	}
	if _, err := profile.LoadBinding(file, name); err != nil {
		return nil, report(stderr, ExitConfig, err.Code, err.Message, err.Action)
	}
	return &clientupdate.Binding{ProfilesFile: file, Profile: name}, ExitSuccess
}

func reportClientsUpdate(ctx context.Context, stderr io.Writer, result clientupdate.Result, err error) int {
	if result.State != "updated" || result.SourceRevision == "" {
		return reportClients(ctx, stderr, err)
	}
	code, diagnosticCode := ExitConfig, "client_update_failed"
	if ctx.Err() != nil {
		code, diagnosticCode = ExitCancelled, "cancelled"
	}
	return report(stderr, code, diagnosticCode, "Client revision "+result.SourceRevision+" was selected, but the update did not finish: "+err.Error()+".", "Run clients status to inspect the selected release and wake helper before retrying.")
}

func reportClientsAutoUpdateStatus(ctx context.Context, stderr io.Writer, enabled bool, err error) int {
	code, diagnosticCode := ExitConfig, "client_update_failed"
	if ctx.Err() != nil {
		code, diagnosticCode = ExitCancelled, "cancelled"
	}
	setting := "off"
	if enabled {
		setting = "on"
	}
	return report(stderr, code, diagnosticCode, "The automatic-update setting was saved as "+setting+", but client status could not be read: "+err.Error()+".", "Run clients status after the status-read problem is resolved.")
}

func reportClients(ctx context.Context, stderr io.Writer, err error) int {
	var service *client.Error
	var binding *profile.Error
	switch {
	case errors.As(err, &service):
		return reportClientError(stderr, err, ctx)
	case ctx.Err() != nil:
		return reportClientError(stderr, ctx.Err(), ctx)
	case errors.As(err, &binding):
		return report(stderr, ExitConfig, binding.Code, binding.Message, binding.Action)
	case errors.Is(err, clientupdate.ErrUnsupported):
		return report(stderr, ExitConfig, "client_update_unsupported", "Client updates need Linux or macOS.", "Replace the programs by hand from a release archive.")
	case errors.Is(err, clientupdate.ErrNotInstalled):
		return report(stderr, ExitConfig, "clients_not_installed", "This machine has no managed client installation.", "Create one with clients update --create.")
	}
	return report(stderr, ExitConfig, "client_update_failed", "The clients were not updated: "+err.Error()+".", "The clients selected before are still in place unless the message says otherwise.")
}
