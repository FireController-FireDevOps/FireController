// Package reviewtiers defines the bounded project sizing contract.
package reviewtiers

import "github.com/FireController-FireDevOps/FireController/internal/strictjson"

type Tier struct {
	MaxFiles  int64 `json:"max_files"`
	CLIMin    int64 `json:"cli_minimum"`
	CLIMax    int64 `json:"cli_maximum"`
	HostedMin int64 `json:"hosted_minimum"`
	HostedMax int64 `json:"hosted_maximum"`
}

type Table [3]Tier

func (t *Table) UnmarshalJSON(body []byte) error {
	var rows []Tier
	if strictjson.Decode(body, &rows) != nil || len(rows) != len(t) {
		return strictjson.ErrSyntax
	}
	var fields []map[string]any
	if strictjson.Decode(body, &fields) != nil {
		return strictjson.ErrSyntax
	}
	for _, row := range fields {
		if len(row) != 5 {
			return strictjson.ErrSyntax
		}
		for _, key := range []string{"max_files", "cli_minimum", "cli_maximum", "hosted_minimum", "hosted_maximum"} {
			if row[key] == nil {
				return strictjson.ErrSyntax
			}
		}
	}
	copy(t[:], rows)
	if !Valid(t) {
		return strictjson.ErrSyntax
	}
	return nil
}

func Valid(t *Table) bool {
	if t == nil {
		return true
	}
	last := int64(0)
	for _, r := range t {
		if r.MaxFiles <= last || r.MaxFiles > 100000 || !bounds(r.CLIMin, r.CLIMax) || !bounds(r.HostedMin, r.HostedMax) {
			return false
		}
		last = r.MaxFiles
	}
	return true
}

func bounds(minimum, maximum int64) bool {
	return minimum >= 0 && minimum <= maximum && maximum >= 1 && maximum <= 1000
}

func BuiltIn() Table {
	return Table{{10, 1, 1, 1, 1}, {40, 2, 2, 1, 1}, {100, 2, 3, 2, 2}}
}
