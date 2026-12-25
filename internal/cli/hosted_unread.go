package cli

import (
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type hostedUnreadReleaseInvocation struct {
	attempt, key string
	request      client.ReleaseUnreadHostedRequest
}

func parseHostedUnreadRelease(args []string) (*hostedUnreadReleaseInvocation, bool) {
	if len(args) == 0 || client.ValidateHostedUnreadAttempt(args[0]) != nil {
		return nil, false
	}
	fields, ok := reviewSourceFlags(args[1:], "--expect-revision", "--operation", "--reason", "--key")
	if !ok || !client.ValidMutationKey(fields["--key"]) {
		return nil, false
	}
	revision, err := strconv.ParseInt(fields["--expect-revision"], 10, 64)
	if err != nil || strconv.FormatInt(revision, 10) != fields["--expect-revision"] {
		return nil, false
	}
	in := hostedUnreadReleaseInvocation{attempt: args[0], key: fields["--key"], request: client.ReleaseUnreadHostedRequest{
		ExpectedRevision: revision, OperationID: fields["--operation"], Reason: fields["--reason"],
	}}
	return &in, client.ValidateReleaseUnreadHosted(in.attempt, in.request) == nil
}
