package client

import (
	"context"
	"net/http"
	"strings"
)

// Person is someone who signs in to the website.
type Person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// People are those on the project: signed in, and able to change it now.
type People struct {
	ProjectID string   `json:"project_id"`
	Items     []Person `json:"items"`
}

func validPersonName(name string, required bool) bool {
	return checkpointText(name, 128, required) && !strings.ContainsAny(name, "\r\n\t")
}

func validPerson(p Person) bool { return validID(p.ID) && validPersonName(p.Name, true) }

func (c *Client) People(ctx context.Context) (People, error) {
	var value People
	if err := c.request(ctx, http.MethodGet, c.projectPath("people"), nil, true, "", nil, http.StatusOK, false, &value); err != nil {
		return People{}, err
	}
	if value.ProjectID != c.identity.ProjectID || value.Items == nil || len(value.Items) > 100 {
		return People{}, invalidResponse()
	}
	for _, person := range value.Items {
		if !validPerson(person) {
			return People{}, invalidResponse()
		}
	}
	return value, nil
}
