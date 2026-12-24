package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
)

func ValidatePagePicture(r pagepicturemodel.Request) error {
	if _, ok := r.Path("project"); !ok {
		return validation()
	}
	return nil
}

// PagePicture asks for a picture of one page of the bound project.
func (c *Client) PagePicture(ctx context.Context, r pagepicturemodel.Request) (pagepicturemodel.Picture, error) {
	if err := ValidatePagePicture(r); err != nil {
		return pagepicturemodel.Picture{}, err
	}
	query := url.Values{"page": {r.Page}, "size": {r.Size}}
	if r.ScrollTo != "" {
		query.Set("scroll_to", r.ScrollTo)
	}
	var out pagepicturemodel.Picture
	err := c.requestWithTimeout(ctx, http.MethodGet, c.projectPath("page-picture"), query, true, "", nil, http.StatusOK, false, &out, pagepicturemodel.MaxResponseBytes, decodeResponse, nil, pagepicturemodel.RequestBudget)
	if err != nil {
		return pagepicturemodel.Picture{}, pagePictureFailure(err)
	}
	return out, nil
}

func pagePictureFailure(err error) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	switch failure.Code {
	case pagepicturemodel.CodeOff:
		failure.Message, failure.Action = "Page pictures are turned off on this FireController.", "Don't retry. An operator can turn on settings.pages.pictures."
	case pagepicturemodel.CodeUnavailable:
		failure.Message, failure.Action = "Page pictures are turned on, but the page picture service is not set up.", "Don't retry. Tell the operator."
	case pagepicturemodel.CodeUnprotected:
		failure.Message, failure.Action = "The connection to the page picture service isn't protected, so no picture was asked for.", "Don't retry. Tell the operator: docs/page-pictures.md lists the connections that work, and the server's log says what is wrong with this one."
	case pagepicturemodel.CodeBusy:
		failure.Message, failure.Action = "Too many page pictures are waiting.", "Try again in about 30 seconds."
	case pagepicturemodel.CodeNoPage:
		failure.Message, failure.Action = "There is no page at that address.", "Use the part of the page's address after /projects/PROJECT/, or delivery for its first page."
	case pagepicturemodel.CodeMoved:
		failure.Message, failure.Action = "The website opened a different page than the one asked for, so no picture was returned.", "Open the address in a browser to see where it leads, and ask for that page instead."
	case pagepicturemodel.CodeFailed:
		failure.Message, failure.Action = "The page picture could not be taken.", "Try once more. If it fails again, report it with request_id."
	}
	return failure
}
