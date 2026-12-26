package historycollect

import "regexp"

const maxCaptureBytes = (8 << 20) + 16384

// SQLite counts TEXT octets in its storage encoding. For a UTF-16 database
// allow up to twice the UTF-8 write budget before copying the text into Go;
// each consumer checks the exact decoded byte budget before hashing/parsing.
const boundedCaptureBodySQL = `CASE WHEN typeof(body_json)='text' AND octet_length(body_json)<=?*octet_length('a') THEN body_json END`

var pagePattern = regexp.MustCompile(`^history_page_[0-9a-f]{32}$`)

type PageSummary struct {
	ID         string `json:"id"`
	Sequence   int64  `json:"sequence"`
	PassNumber int64  `json:"pass_number"`
	PullNumber int64  `json:"pull_number"`
	Resource   string `json:"resource"`
	Page       int64  `json:"page"`
	Count      int64  `json:"count"`
	SHA256     string `json:"sha256"`
	CreatedAt  string `json:"created_at"`
}
