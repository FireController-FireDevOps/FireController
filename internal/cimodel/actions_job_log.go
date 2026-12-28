package cimodel

type ActionsJobLogText struct {
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

type ActionsJobLog struct {
	ProjectID    string              `json:"project_id"`
	Repository   string              `json:"repository"`
	RepositoryID int64               `json:"repository_id"`
	ObservedAt   string              `json:"observed_at"`
	JobID        int64               `json:"job_id"`
	TotalBytes   *int64              `json:"total_bytes,omitempty"`
	TotalLines   *int64              `json:"total_lines,omitempty"`
	ScannedLines int64               `json:"scanned_lines"`
	Truncated    bool                `json:"truncated"`
	ScannedBytes int64               `json:"scanned_bytes"`
	ResumeOffset *int64              `json:"resume_offset,omitempty"`
	FailureLines *int64              `json:"failure_lines,omitempty"`
	Excerpts     []ActionsJobLogText `json:"excerpts,omitempty"`
	MoreFailures []int64             `json:"more_failure_offsets,omitempty"`
	OmittedText  int                 `json:"omitted_excerpts,omitempty"`
	Tail         *ActionsJobLogText  `json:"tail,omitempty"`
	Page         *ActionsJobLogText  `json:"page,omitempty"`
	NextOffset   *int64              `json:"next_offset,omitempty"`
}
