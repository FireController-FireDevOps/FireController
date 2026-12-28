package cli

import (
	"slices"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func jobQuestionOption(operation, flag string) bool {
	if operation == "question" {
		return slices.Contains([]string{"--key", "--expect-revision", "--follow-up", "--withdraw", "--send-to"}, flag)
	}
	return operation == "ask" && slices.Contains([]string{"--key", "--question", "--detail", "--option", "--recommended", "--held-step", "--for", "--attach"}, flag)
}

// parseJobQuestion reads `jobs ask` and `jobs question`.
func parseJobQuestion(operation string, args []string) (*mutationInvocation, bool) {
	call := &mutationInvocation{operation: "jobs " + operation}
	values, switches := map[string]string{}, map[string]bool{}
	var positions, options, files []string
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			positions = append(positions, args[i])
			continue
		}
		if operation == "ask" && args[i] == "--whole-job" || operation == "question" && args[i] == "--accept" {
			if switches[args[i]] {
				return nil, false
			}
			switches[args[i]] = true
			continue
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		if !jobQuestionOption(operation, flag) {
			return nil, false
		}
		if !assigned {
			i++
			if i >= len(args) {
				return nil, false
			}
			value = args[i]
		}
		if flag == "--option" {
			options = append(options, value)
			continue
		}
		if flag == "--attach" {
			files = append(files, value)
			continue
		}
		if _, repeated := values[flag]; repeated {
			return nil, false
		}
		values[flag] = value
	}
	call.key = values["--key"]
	if len(positions) == 0 || !validResourceID(positions[0]) || !validMutationKey(call.key) {
		return nil, false
	}
	call.id = positions[0]
	if operation == "ask" {
		call.ask = client.AskJobQuestionRequest{Question: values["--question"], Detail: values["--detail"], Options: options,
			Recommended: values["--recommended"], HeldStep: values["--held-step"], WholeJob: switches["--whole-job"], ForUser: strings.TrimSpace(values["--for"]), Files: files}
		return call, len(positions) == 1 && client.ValidateAskJobQuestion(call.ask) == nil
	}
	if len(positions) != 2 || !validResourceID(positions[1]) {
		return nil, false
	}
	call.itemID = positions[1]
	revision, err := strconv.ParseInt(values["--expect-revision"], 10, 64)
	if err != nil {
		return nil, false
	}
	call.question = client.UpdateJobQuestionRequest{ExpectedRevision: revision}
	chosen := 0
	if switches["--accept"] {
		call.question.Action, chosen = "accept", 1
	}
	for flag, action := range map[string]string{"--follow-up": "follow_up", "--withdraw": "withdraw"} {
		if text, ok := values[flag]; ok {
			call.question.Action, call.question.Text = action, text
			chosen++
		}
	}
	if person, ok := values["--send-to"]; ok {
		call.question.Action, call.question.ForUser = "send_to", strings.TrimSpace(person)
		chosen++
	}
	return call, chosen == 1 && client.ValidateUpdateJobQuestion(call.question) == nil
}
