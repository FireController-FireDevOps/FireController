package cli

import "strconv"

type laneAuditArguments struct {
	Channel string
	Before  int64
	Limit   int
}

func isLaneAuditCommand(command string) bool {
	return command == "lane-diagnostic" || command == "decision-history"
}
func parseLaneAudit(command string, args []string) (laneAuditArguments, bool) {
	v := laneAuditArguments{Limit: 50}
	if !isLaneAuditCommand(command) || len(args)%2 != 0 {
		return v, false
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i += 2 {
		key, raw := args[i], args[i+1]
		if seen[key] {
			return v, false
		}
		seen[key] = true
		switch key {
		case "--channel":
			v.Channel = raw
		case "--before", "--limit":
			if command != "decision-history" {
				return v, false
			}
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw {
				return v, false
			}
			if key == "--before" {
				v.Before = n
			} else {
				if n > 100 {
					return v, false
				}
				v.Limit = int(n)
			}
		default:
			return v, false
		}
	}
	return v, v.Channel == "cli" || v.Channel == "hosted"
}
