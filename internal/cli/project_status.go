package cli

import (
	"strconv"
	"strings"
)

func parseJobChanges(args []string) (int, bool) {
	if len(args) == 0 {
		return 0, true
	}
	value, assigned := strings.CutPrefix(args[0], "--days=")
	if !assigned {
		if args[0] != "--days" || len(args) != 2 {
			return 0, false
		}
		value = args[1]
	} else if len(args) != 1 {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	return n, err == nil && n >= 1 && n <= 30 && strconv.Itoa(n) == value
}
