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
	if len(raw) > 4096 || strictjson.Decode(raw, &args.pagePicture) != nil {
		return args, invalidArguments()
	}
	// The schema permits omission of optional strings, not explicit null or empty values.
	// Decode the present fields before applying the omitted-size default.
	var fields map[string]*string
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	for _, value := range fields {
		if value == nil || *value == "" {
			return args, invalidArguments()
		}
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
	return definition{pagePictureTool, "Take a picture of any live FireController page of the bound project, with the page's visible text. Use it to check a page you changed once it is live, Settings included. It opens the page view-only, so buttons that change things and manager-only sections are missing; check those on a local copy. It shows one screen: use scroll_to to see further down. Requests wait their turn; one takes a few seconds. An operator can turn page pictures off; the answer then says so.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"page"}, "properties": map[string]any{
		"page":      map[string]any{"type": "string", "minLength": 1, "maxLength": pagepicturemodel.MaxPageBytes, "description": "The page's address after /projects/PROJECT/, such as reviews, reviews/pulls/12, jobs/JOB_ID, search?q=words or settings?section=how-you-work. delivery is the project's first page."},
		"size":      map[string]any{"type": "string", "enum": pagepicturemodel.Sizes(), "description": "Default desktop."},
		"scroll_to": map[string]any{"type": "string", "minLength": 1, "maxLength": pagepicturemodel.MaxScrollBytes, "description": "Start the picture further down: a position in pixels such as 1800, or words from the heading or row to show."},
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
		ScrolledTo     int      `json:"scrolled_to"`
		SectionFound   bool     `json:"section_found"`
		CutOff         bool     `json:"cut_off"`
		FailedRequests []string `json:"failed_requests"`
		Text           string   `json:"text"`
	}{picture.Path, picture.Size, picture.State, picture.PageHeight, picture.ScrolledTo, picture.SectionFound, picture.CutOff, picture.FailedRequests, picture.Text}, false)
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
