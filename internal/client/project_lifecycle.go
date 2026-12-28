package client

// ForProject addresses another project with the same credential and no
// acting worker, for a manager's setup calls in a project it just created or
// also manages. The service still checks that the credential may act there.
func (c *Client) ForProject(project string) (*Client, error) {
	if !validID(project) {
		return nil, validation()
	}
	copy := *c
	copy.identity.ProjectID = project
	copy.identity.WorkerID = ""
	return &copy, nil
}

// ForProjectWorker also acts as one of that project's workers, when named.
func (c *Client) ForProjectWorker(project, worker string) (*Client, error) {
	copy, err := c.ForProject(project)
	if err != nil || worker == "" {
		return copy, err
	}
	if !validID(worker) {
		return nil, validation()
	}
	copy.identity.WorkerID = worker
	return copy, nil
}
