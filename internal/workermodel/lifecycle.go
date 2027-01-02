package workermodel

const (
	Temporary    = "temporary"
	Permanent    = "permanent"
	TypeRequired = "Choose worker_type temporary or permanent."
)

func ValidType(value string) bool {
	return value == Temporary || value == Permanent
}
