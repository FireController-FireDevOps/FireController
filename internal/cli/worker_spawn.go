package cli

import (
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func parseWorkerSpawn(in *ownerManagementInvocation, args []string) (*ownerManagementInvocation, bool) {
	allowed := map[string]bool{
		"--name": true, "--worker-type": true, "--job": true, "--expect-revision": true, "--title": true, "--key": true,
		"--host": true, "--kind": true, "--model": true, "--effort": true, "--permission-mode": true, "--show-visitors": true,
	}
	files := map[string]int{"--role-brief": workerspawn.MaxRoleBrief, "--brief": workerspawn.MaxJobBrief, "--extra-instructions": workerspawn.MaxExtraInstructions}
	for flag := range files {
		allowed[flag], allowed[flag+"-file"] = true, true
	}
	values, ok := uniqueFlags(args, allowed)
	if !ok || !validMutationKey(values["--key"]) {
		return nil, false
	}
	settings := workerspawn.Request{Model: values["--model"], Effort: values["--effort"], WorkerType: values["--worker-type"]}
	if field, missing := settings.MissingSettings(); missing != "" {
		in.argumentDiagnostic = &diagnostic{
			Code: "invalid_arguments", Message: missing,
			Action: "Add --" + strings.ReplaceAll(field, "_", "-") + " and run the command again. No request was sent.",
		}
		return in, false
	}
	for flag := range files {
		if values[flag] != "" && values[flag+"-file"] != "" {
			return nil, false
		}
	}
	if ok, _ := loadTextFiles(values, files); !ok {
		return nil, false
	}
	if raw, present := values["--show-visitors"]; present && raw != "true" && raw != "false" {
		return nil, false
	}
	var revision int64
	if raw := values["--expect-revision"]; raw != "" {
		var err error
		revision, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || revision <= 0 {
			return nil, false
		}
	}
	in.key = values["--key"]
	in.spawn = workerspawn.Request{
		Name: values["--name"], WorkerType: values["--worker-type"], JobID: values["--job"], ExpectedRevision: revision,
		Title: values["--title"], Brief: values["--brief"], RoleBrief: values["--role-brief"],
		Host: values["--host"], Kind: values["--kind"], Model: values["--model"], Effort: values["--effort"],
		PermissionMode: values["--permission-mode"], ExtraInstructions: values["--extra-instructions"],
		ShowVisitors: values["--show-visitors"] == "true",
	}
	return in, in.spawn.Valid()
}
