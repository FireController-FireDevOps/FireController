// Package coordimportmodel contains the stored shapes of the jobs and messages
// that the removed coordination import created.
package coordimportmodel

type PreparedJob struct {
	SourceKey      string               `json:"source_key"`
	Title          string               `json:"title"`
	Brief          string               `json:"brief"`
	WorkerID       string               `json:"worker_id"`
	Status         string               `json:"status"`
	CreatedAt      string               `json:"created_at"`
	UpdatedAt      string               `json:"updated_at"`
	SourceRevision int64                `json:"source_revision"`
	Checkpoints    []PreparedCheckpoint `json:"checkpoints"`
}

type PreparedCheckpoint struct {
	SourceKey string   `json:"source_key"`
	ActorID   string   `json:"actor_id"`
	WorkerID  string   `json:"worker_id"`
	Done      string   `json:"done"`
	Next      string   `json:"next"`
	Blocker   string   `json:"blocker"`
	CreatedAt string   `json:"created_at"`
	Evidence  []string `json:"evidence"`
}
