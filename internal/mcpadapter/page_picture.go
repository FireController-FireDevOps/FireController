package mcpadapter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const pagePictureTool = "page_picture"

func pagePictureArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	if len(raw) > 1024 || strictjson.Decode(raw, &args.pagePicture) != nil {
		return args, invalidArguments()
	}
	if args.pagePicture.Size == "" {
		args.pagePicture.Size = "desktop"
	}
	if client.ValidatePagePicture(args.pagePicture) != nil {
		return args, invalidArguments()
	}
	return args, nil
}

func pagePictureDefinition() definition {
	return definition{pagePictureTool, "Take a picture of one live FireController page of the bound project, as a view-only visitor sees it, with the page's visible text. Mainly for checking FireController's own pages. Shows only what you can already read; settings and buttons that change things are not shown. Requests wait their turn; one takes a few seconds. An operator can turn page pictures off; the answer then says so.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"page"}, "properties": map[string]any{
		"page": map[string]any{"type": "string", "enum": pagepicturemodel.Pages()},
		"id":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Required for job, worker, note, conversation, pull_request (its number) and review_run; omit otherwise."},
		"size": map[string]any{"type": "string", "enum": pagepicturemodel.Sizes(), "description": "Default desktop."},
	}}}
}

// pagePictureResult returns the image as an image, and everything else as text.
func pagePictureResult(picture pagepicturemodel.Picture) *mcp.CallToolResult {
	image, err := base64.StdEncoding.DecodeString(picture.Image)
	if err != nil || len(image) == 0 {
		return resultFailure(diagnostic("output_invalid", "The page picture could not be read.", "Try once more."))
	}
	response := result(struct {
		Path           string   `json:"path"`
		Size           string   `json:"size"`
		State          string   `json:"state"`
		PageHeight     int      `json:"page_height"`
		CutOff         bool     `json:"cut_off"`
		FailedRequests []string `json:"failed_requests"`
		Text           string   `json:"text"`
	}{picture.Path, picture.Size, picture.State, picture.PageHeight, picture.CutOff, picture.FailedRequests, picture.Text}, false)
	if !response.IsError {
		response.Content = append(response.Content, &mcp.ImageContent{Data: image, MIMEType: "image/png"})
	}
	return response
}

// hidePagePictures leaves the tool out of a hosted tool list while the setting
// is off. It stays callable, so a client holding an older list gets the plain
// "turned off" answer. Local adapters always list it: their discovery never
// contacts the service, so a restart there cannot hide a tool for a session.
func hidePagePictures(ctx context.Context, store *core.Store, listed mcp.Result) {
	tools, ok := listed.(*mcp.ListToolsResult)
	named := func(tool *mcp.Tool) bool { return tool.Name == pagePictureTool }
	if ok && slices.ContainsFunc(tools.Tools, named) && !pagepicture.Enabled(ctx, store) {
		tools.Tools = slices.DeleteFunc(tools.Tools, named)
	}
}
