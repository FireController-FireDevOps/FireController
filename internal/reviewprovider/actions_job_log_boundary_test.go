package reviewprovider

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestAdjacentJobLogBoundaryContext(t *testing.T) {
	lines := func(prefix string, count int) string {
		var out strings.Builder
		for i := range count {
			out.WriteString(prefix + strconv.Itoa(i) + "\n")
		}
		return out.String()
	}
	h, s := lines("head ", JobLogContextBefore+5), lines("suffix ", JobLogContextAfter+5)
	for _, c := range []struct{ name, head, tail string }{
		{"first suffix line", h, "FAILURE: suffix\n" + s},
		{"last head line", h + "FAILURE: head\n", s},
	} {
		t.Run(c.name, func(t *testing.T) {
			scan := func(input string, base int64, cutLast bool) (ActionsJobLog, int64) {
				t.Helper()
				got, end, err := scanJobLog(strings.NewReader(input), base, -1, false, cutLast)
				if err != nil {
					t.Fatal(err)
				}
				return got, end
			}
			want, _ := scan(c.head+c.tail, 0, false)
			head, end := scan(c.head, 0, true)
			tail, _ := scan(c.tail, end, false)
			// Neither a gap nor an overlapping range may bridge context.
			for _, nonAdjacent := range []int64{end - 1, end + 1} {
				stitchJobLogBoundary(head.Excerpts, &head, nonAdjacent, &tail)
				got := append(append([][]ActionsJobLogLine{}, head.Excerpts...), tail.Excerpts...)
				if reflect.DeepEqual(got, want.Excerpts) {
					t.Fatal("stitched nonadjacent ranges")
				}
			}
			stitchJobLogBoundary(head.Excerpts, &head, end, &tail)
			got := append(append([][]ActionsJobLogLine{}, head.Excerpts...), tail.Excerpts...)
			if !reflect.DeepEqual(got, want.Excerpts) {
				t.Fatalf("stitched window differs from a whole scan: got %v, want %v", got, want.Excerpts)
			}
			if head.Failures+tail.Failures != want.Failures || head.ScannedBytes+tail.ScannedBytes != want.ScannedBytes ||
				head.TotalLines+tail.TotalLines != want.TotalLines {
				t.Fatal("stitched context changed scan accounting")
			}
		})
	}
}

func TestAdjacentJobLogBoundaryDoesNotRepeatOwnedLines(t *testing.T) {
	headText := "before\nFAILURE: head\n"
	tailText := "suffix context\nFAILURE: suffix\n"
	head, end, err := scanJobLog(strings.NewReader(headText), 0, -1, false, true)
	if err != nil {
		t.Fatal(err)
	}
	tail, _, err := scanJobLog(strings.NewReader(tailText), end, -1, false, false)
	if err != nil {
		t.Fatal(err)
	}
	stitchJobLogBoundary(head.Excerpts, &head, end, &tail)
	if len(head.Excerpts) != 1 || len(tail.Excerpts) != 1 ||
		head.Excerpts[0][len(head.Excerpts[0])-1].Offset >= tail.Excerpts[0][0].Offset {
		t.Fatal("adjacent independent windows overlap or were silently merged")
	}
}
