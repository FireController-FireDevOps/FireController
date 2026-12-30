package cli

import (
	"context"

	"path/filepath"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type subagentReviewInvocation struct {
	operation string
	id        string
	file      string
	key       string
	record    client.SubagentRecordRequest
	update    client.SubagentUpdateRequest
}

func parseSubagentReview(call invocation, args []string) (invocation, bool) {
	if call.subcommand != "subagent-read" && call.subcommand != "subagent-record" && call.subcommand != "subagent-update" {
		return call, false
	}
	in := &subagentReviewInvocation{operation: call.subcommand}
	if in.operation == "subagent-read" {
		if len(args) != 1 || client.ValidateSubagentRunID(args[0]) != nil {
			return call, false
		}
		in.id = args[0]
		call.subagentReview = in
		return call, true
	}
	if in.operation == "subagent-update" {
		if len(args) == 0 || client.ValidateSubagentRunID(args[0]) != nil {
			return call, false
		}
		in.id = args[0]
		args = args[1:]
	}
	values, ok := reviewRunFlags(args, []string{"--file", "--key"})
	if !ok || !filepath.IsAbs(values["--file"]) || len(values["--file"]) > 4096 || !client.ValidMutationKey(values["--key"]) {
		return call, false
	}
	in.file, in.key = values["--file"], values["--key"]
	call.subagentReview = in
	return call, true
}
func prepareSubagentReview(ctx context.Context, in *subagentReviewInvocation) error {
	if in.operation == "subagent-read" {
		return nil
	}
	body, err := readOwnerPrivateJSON(ctx, in.file)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &client.Error{Code: "invalid_subagent_file", Message: "Select an owner-private regular UTF-8 JSON file within 256 KiB.", Action: "Correct the selected file locally and retain the exact request and key for recovery.", Status: 400}
	}
	if in.operation == "subagent-record" {
		in.record, err = client.DecodeSubagentRecordDocument(body)
	} else {
		in.update, err = client.DecodeSubagentUpdateDocument(body)
	}
	return err
}
