package reviewprovider

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode"
)

const pullMergeTargetQuery = `query($owner:String!,$repo:String!,$number:Int!){repository(owner:$owner,name:$repo){mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed pullRequest(number:$number){id ` + metadataPairFields + `}}}`

// PullMergeTarget is one fresh GitHub observation of a specific PR and the
// merge methods allowed by its repository. The Node ID stays in the adapter.
type PullMergeTarget struct {
	Pull       Pull
	Repository Repository
	nodeID     string
	method     string
}

func (g *GitHub) ReadPullMergeTarget(ctx context.Context, repository string, repositoryID, number int64) (PullMergeTarget, error) {
	if !validRepositorySelector(repository) || repositoryID <= 0 || !validPullNumber(number) {
		return PullMergeTarget{}, invalidSelector()
	}
	owner, name, _ := strings.Cut(repository, "/")
	var data struct {
		Repository *struct {
			Merge  *bool             `json:"mergeCommitAllowed"`
			Squash *bool             `json:"squashMergeAllowed"`
			Rebase *bool             `json:"rebaseMergeAllowed"`
			Pull   *metadataPairPull `json:"pullRequest"`
		} `json:"repository"`
	}
	err := g.pullMergeGraphQL(ctx, pullMergeTargetQuery, map[string]any{"owner": owner, "repo": name, "number": number}, false, &data)
	if err != nil {
		return PullMergeTarget{}, err
	}
	r := data.Repository
	if r == nil || r.Pull == nil || r.Merge == nil || r.Squash == nil || r.Rebase == nil || r.Pull.NodeID == "" || len(r.Pull.NodeID) > 256 {
		return PullMergeTarget{}, invalidResponse(false, http.StatusOK)
	}
	p := metadataPull(*r.Pull, repositoryID, repository, number)
	if p.Err != nil {
		return PullMergeTarget{}, p.Err
	}
	if r.Pull.AutoMerge != nil && p.Pull.State == "open" && p.Pull.AutoMerge == nil {
		return PullMergeTarget{}, invalidResponse(false, http.StatusOK)
	}
	target := PullMergeTarget{Pull: p.Pull, Repository: p.Repository, nodeID: r.Pull.NodeID}
	switch {
	case *r.Merge:
		target.method = "MERGE"
	case *r.Squash:
		target.method = "SQUASH"
	case *r.Rebase:
		target.method = "REBASE"
	}
	return target, nil
}

// ChangePullMerge issues a single explicit GitHub mutation. The response
// includes fresh source facts so the caller can refresh its retained PR.
func (g *GitHub) ChangePullMerge(ctx context.Context, target PullMergeTarget, action, key string) (Pull, error) {
	if target.nodeID == "" || !validSHA(target.Pull.HeadSHA) {
		return Pull{}, invalidSelector()
	}
	input := map[string]any{"pullRequestId": target.nodeID, "clientMutationId": key}
	var mutation, shape string
	switch action {
	case "enable":
		mutation, shape = "enablePullRequestAutoMerge", "EnablePullRequestAutoMergeInput"
	case "disable":
		mutation, shape = "disablePullRequestAutoMerge", "DisablePullRequestAutoMergeInput"
	case "merge":
		mutation, shape = "mergePullRequest", "MergePullRequestInput"
	default:
		return Pull{}, invalidSelector()
	}
	if action != "disable" {
		if target.method == "" {
			return Pull{}, providerError("github_merge_no_method", "GitHub has no allowed merge method for this repository.", http.StatusConflict, 0, false)
		}
		input["expectedHeadOid"] = target.Pull.HeadSHA
		input["mergeMethod"] = target.method
	}
	query := `mutation($input:` + shape + `!){result:` + mutation + `(input:$input){pullRequest{id ` + metadataPairFields + `}}}`
	var data struct {
		Result *struct {
			Pull *metadataPairPull `json:"pullRequest"`
		} `json:"result"`
	}
	// GitHub can pin the head but not the base. Narrow the retarget
	// window without dropping the post-write comparison below.
	fresh, err := g.ReadPullMergeTarget(ctx, target.Repository.FullName, target.Repository.ID, target.Pull.Number)
	if err != nil {
		return Pull{}, err
	}
	if fresh.nodeID != target.nodeID || fresh.Pull.HeadSHA != target.Pull.HeadSHA || fresh.Pull.BaseRef != target.Pull.BaseRef {
		return Pull{}, providerError("github_merge_target_changed", "The pull request changed. Refresh it before trying again.", http.StatusConflict, 0, false)
	}
	if err := g.pullMergeGraphQL(ctx, query, map[string]any{"input": input}, true, &data); err != nil {
		return Pull{}, err
	}
	if data.Result == nil || data.Result.Pull == nil || data.Result.Pull.NodeID != target.nodeID {
		return Pull{}, invalidResponse(true, http.StatusOK)
	}
	p := metadataPull(*data.Result.Pull, target.Repository.ID, target.Repository.FullName, target.Pull.Number)
	if p.Err != nil || p.Pull.HeadSHA != target.Pull.HeadSHA || p.Pull.BaseRef != target.Pull.BaseRef ||
		data.Result.Pull.AutoMerge != nil && p.Pull.State == "open" && p.Pull.AutoMerge == nil {
		return Pull{}, invalidResponse(true, http.StatusOK)
	}
	return p.Pull, nil
}

type githubGraphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// clearRefusalTypes are GitHub's error types that say a mutation changed nothing.
var clearRefusalTypes = []string{"UNPROCESSABLE", "FORBIDDEN", "UNAUTHORIZED", "INSUFFICIENT_SCOPES", "NOT_FOUND", "STALE_DATA", "RATE_LIMITED"}

// RecheckRefusal reports the refusals that a finished gate recheck clears: the
// gate's check is missing from a new test merge, or the branch just moved. It
// goes by the wording, because GitHub doesn't document their type.
func RecheckRefusal(message string) bool {
	return strings.Contains(message, `"`+MergeGateContext+`" is expected`) || strings.Contains(message, "Base branch was modified")
}

func (g *GitHub) pullMergeGraphQL(ctx context.Context, query string, variables map[string]any, mutation bool, result any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return invalidSelector()
	}
	var response struct {
		Data   *map[string]json.RawMessage `json:"data"`
		Errors []githubGraphQLError        `json:"errors"`
	}
	if mutation {
		if err := g.requestJSON(ctx, http.MethodPost, "/graphql", nil, body, http.StatusOK, &response); err != nil {
			return err
		}
	} else {
		if ctx == nil || ctx.Err() != nil {
			return providerTransportError(ctx, nil, false)
		}
		if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
			return providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
		}
		data, headers, status, err := g.pullReviewPage(ctx, body)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return statusError(&http.Response{StatusCode: status, Header: headers}, false)
		}
		if decodeProviderJSON(data, &response) != nil {
			return invalidResponse(false, status)
		}
	}
	if len(response.Errors) > 0 {
		// A partial mutation response cannot authorize a second mutation.
		if mutation && response.Data != nil {
			data := *response.Data
			if len(data) != 1 || strings.TrimSpace(string(data["result"])) != "null" {
				return invalidResponse(true, http.StatusOK)
			}
		}
		if len(response.Errors) == 1 {
			e := response.Errors[0]
			switch e.Type {
			case "FORBIDDEN", "UNAUTHORIZED":
				return providerError("provider_unauthorized", "GitHub rejected authorization.", http.StatusForbidden, 0, false)
			}
			message := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e.Message)), ".")
			// GitHub sometimes doubles the subject: "Pull request Pull request is in …".
			message = strings.Replace(message, "pull request pull request ", "pull request ", 1)
			// GitHub arms auto-merge only while a requirement is outstanding.
			// UNSTABLE (a non-required check failing or pending) and HAS_HOOKS
			// already meet every requirement, so GitHub refuses like CLEAN.
			if mutation && e.Type == "UNPROCESSABLE" && (message == "pull request is in clean status" ||
				message == "pull request is in unstable status" || message == "pull request is in has_hooks status" ||
				message == "pull request is already mergeable") {
				return providerError("github_merge_clean", "GitHub reports that this pull request is ready to merge.", http.StatusConflict, 0, false)
			}
		}
		// Any other error, such as "Something went wrong while executing your
		// query", can follow a merge that went through.
		unknown := mutation && slices.ContainsFunc(response.Errors, func(e githubGraphQLError) bool {
			return !slices.Contains(clearRefusalTypes, e.Type) && !RecheckRefusal(e.Message)
		})
		text := githubRefusalText(response.Errors)
		if unknown {
			slog.WarnContext(ctx, "GitHub answered a merge action with an unclear error", "type", response.Errors[0].Type, "reason", text)
		}
		return providerError("github_merge_refused", "GitHub refused the merge action: "+text, http.StatusConflict, 0, unknown)
	}
	data, err := json.Marshal(response.Data)
	if err != nil || response.Data == nil || decodeProviderJSON(data, result) != nil {
		return invalidResponse(mutation, http.StatusOK)
	}
	return nil
}

// githubRefusalText carries GitHub's own wording to the person, bounded and
// reduced to printable text.
func githubRefusalText(errs []githubGraphQLError) string {
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		text := strings.Join(strings.FieldsFunc(e.Message, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }), " ")
		if text != "" {
			parts = append(parts, text)
		}
	}
	text := strings.Join(parts, "; ")
	if text == "" {
		return "no reason given."
	}
	if runes := []rune(text); len(runes) > 300 {
		text = string(runes[:300]) + "…"
	}
	return text
}
