package reviewruntime

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// TestRecordReviewReplay turns one exported attempt into a scrubbed recording:
//
//	FC_REPLAY_EXPORT=PRIVATE_DIR/review_attempt_... FC_REPLAY_NAME=short-name \
//	FC_REPLAY_NOTE="What this exchange once broke" \
//	go test ./internal/reviewruntime -run TestRecordReviewReplay
//
// When a later fix makes the exchange end better than the live review did, set
// FC_REPLAY_ENDS to the ending the failure prints. It writes the recording only when the scrubbed exchange runs exactly as the
// original does, apart from its text (docs/review-replay.md).
func TestRecordReviewReplay(t *testing.T) {
	source, name, note := os.Getenv("FC_REPLAY_EXPORT"), os.Getenv("FC_REPLAY_NAME"), os.Getenv("FC_REPLAY_NOTE")
	if source == "" {
		t.Skip("set FC_REPLAY_EXPORT to record")
	}
	if !regexp.MustCompile(`^[a-z0-9-]{3,60}$`).MatchString(name) || note == "" {
		t.Fatal("set FC_REPLAY_NAME (lower case and dashes) and FC_REPLAY_NOTE")
	}
	original, live := readReplayExport(t, source)
	run := func(recording replayRecording) replayExpectation {
		raw, err := json.Marshal(recording)
		if err != nil {
			t.Fatal(err)
		}
		var result replayExpectation
		synctest.Test(t, func(t *testing.T) { result = runRecording(t, raw) })
		return result
	}
	// Compare everything except the reviewed text itself.
	shape := func(e replayExpectation) any {
		findings := []string{}
		for _, f := range e.Findings {
			findings = append(findings, strings.Join([]string{f.Kind, f.Severity, strconv.FormatInt(f.Line, 10), strconv.FormatBool(f.Path != "")}, " "))
		}
		return []any{e.Course, e.Reading, findings, len(e.Limits)}
	}
	want := run(original)
	t.Logf("original runs as %v with %d findings", want.Course, len(want.Findings))
	ending := fmt.Sprintf("%s, %d findings", want.Course[len(want.Course)-1], len(want.Findings))
	settled := fmt.Sprintf("%s %s, %d findings", live.State, live.Reason, live.Findings)
	if ending != settled && ending != os.Getenv("FC_REPLAY_ENDS") {
		t.Fatalf("the replay ended %q; the live review ended %q", ending, settled)
	}
	same := func(candidate replayRecording) bool { return reflect.DeepEqual(shape(run(candidate)), shape(want)) }
	recording := original
	for len(recording.Frames) > 1 {
		shorter := recording
		shorter.Frames = recording.Frames[:len(recording.Frames)-1]
		if !same(shorter) {
			break
		}
		recording = shorter
	}
	recording = withoutSettledHistory(recording.without(nil), same)
	recording = newReplayScrubber(t, filepath.Join(filepath.Dir(source), "template-lines.json"), live.Private).recording(recording)
	recording.Note = note
	got := run(recording)
	if !reflect.DeepEqual(shape(got), shape(want)) {
		t.Fatalf("scrubbing changed the outcome\noriginal: %v\nscrubbed: %v", shape(want), shape(got))
	}
	recording.Expect = got
	if fresh := addReplayWords(t, recording); len(fresh) > 0 {
		t.Logf("read these new words before committing: %s", strings.Join(fresh, " "))
	}
	path := filepath.Join("testdata", "replay", name+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(recording); err != nil {
		t.Fatal(err)
	}
}

// replayLiveResult is how the live service settled the exported attempt.
type replayLiveResult struct {
	State, Reason string
	Findings      int
	// Private names the account and repository the review belonged to.
	Private []string
}

// addReplayWords extends the list of words recordings may hold.
func addReplayWords(t *testing.T, recording replayRecording) []string {
	t.Helper()
	known := replayKnownWords(t)
	fresh := []string{}
	for _, word := range recording.words() {
		if !known[word] {
			known[word] = true
			fresh = append(fresh, word)
		}
	}
	if err := os.WriteFile(replayWordList, []byte(strings.Join(slices.Sorted(maps.Keys(known)), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return fresh
}

func readReplayExport(t *testing.T, source string) (replayRecording, replayLiveResult) {
	t.Helper()
	var facts struct {
		Operation, Attempt string
		State, Reason      string
		Evidence           *reviewexec.ReviewEvidence
		Anchor             struct {
			Repository string
			Candidate  string `json:"candidate_sha"`
			Base       string `json:"base_sha"`
			Parent     string `json:"parent_sha"`
			MergeBase  string `json:"merge_base_sha"`
		}
		Activity *struct {
			Trigger  string    `json:"trigger_id"`
			Check    int64     `json:"check_run_id"`
			Started  time.Time `json:"check_started_at"`
			Finished time.Time `json:"check_finished_at"`
			Stopped  bool      `json:"check_stopped"`
		}
	}
	raw, err := os.ReadFile(filepath.Join(source, "facts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	ids := strings.NewReplacer(facts.Operation, "{{operation}}", facts.Attempt, "{{attempt}}")
	fixed := func(text string) string {
		return replayCommitName.ReplaceAllStringFunc(ids.Replace(text), func(hash string) string {
			for _, known := range [][2]string{{"head", facts.Anchor.Candidate}, {"base", facts.Anchor.Base}, {"base", facts.Anchor.Parent}, {"base", facts.Anchor.MergeBase}} {
				if hash == known[1] {
					return "{{" + known[0] + "}}"
				}
				if strings.HasPrefix(known[1], hash) {
					return "{{" + known[0] + ":" + strconv.Itoa(len(hash)) + "}}"
				}
			}
			return hash
		})
	}
	paths, _ := filepath.Glob(filepath.Join(source, facts.Attempt+"-hosted-*.json"))
	records := []HostedCaptureRecord{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var envelope hostedCaptureEnvelope
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		// CodeRabbit addresses its replies to whoever posted the command.
		login := strings.NewReplacer("@"+envelope.Record.PostingActor.Login, "@"+replayPosterLogin)
		if err := json.Unmarshal([]byte(fixed(login.Replace(string(raw)))), &envelope); err != nil {
			t.Fatal(err)
		}
		records = append(records, envelope.Record)
	}
	if len(records) == 0 {
		t.Fatal("no captures")
	}
	slices.SortFunc(records, func(a, b HostedCaptureRecord) int { return a.Snapshot.ObservedAt.Compare(b.Snapshot.ObservedAt) })
	var result replayRecording
	poster, provider := records[0].PostingActor.ID, records[0].ProviderActor.ID
	person := func(a reviewprovider.Author) reviewprovider.Author {
		switch a.ID {
		case poster:
			return reviewprovider.Author{ID: replayPosterID, Login: replayPosterLogin, Kind: a.Kind}
		case provider:
			return reviewprovider.Author{ID: replayBotID, Login: "synthetic-provider", Kind: a.Kind}
		}
		return reviewprovider.Author{ID: 30, Login: "synthetic-other", Kind: a.Kind}
	}
	for _, record := range records {
		for _, c := range record.Snapshot.IssueComments {
			if c.Author.ID == poster && strings.Contains(c.Body, "attempt={{attempt}}") {
				if strings.HasPrefix(c.Body, "@coderabbitai rate limit") {
					result.QueryID, result.QueryAt = c.ID, c.CreatedAt
				} else {
					result.TriggerID, result.TriggerAt = c.ID, c.CreatedAt
				}
			}
		}
	}
	if result.QueryID == 0 {
		t.Fatal("the captures hold no allowance query")
	}
	if a := facts.Activity; a != nil && a.Check != 0 {
		result.Check = &replayCheck{ID: a.Check, StartedAt: a.Started, FinishedAt: a.Finished}
		if !a.Finished.IsZero() {
			result.Check.Conclusion = "success"
			if a.Stopped {
				result.Check.Conclusion = "failure"
			}
		}
	}
	// An allowance poll reads comments only: give the first ones the reviews
	// that the first full read shows were already there.
	if full := slices.IndexFunc(records, func(r HostedCaptureRecord) bool { return r.Snapshot.Reviews != nil }); full > 0 {
		for i := range records[:full] {
			at := records[i].Snapshot.ObservedAt
			records[i].Snapshot.Reviews = slices.DeleteFunc(slices.Clone(records[full].Snapshot.Reviews), func(r reviewprovider.HostedReview) bool { return !r.SubmittedAt.Before(at) })
			records[i].Snapshot.ReviewComments = slices.DeleteFunc(slices.Clone(records[full].Snapshot.ReviewComments), func(r reviewprovider.ReviewComment) bool { return !r.UpdatedAt.Before(at) })
		}
	}
	add := func(snapshot reviewprovider.HostedPublicationSnapshot, at time.Time) {
		frame := replayFrame{At: at}
		for _, c := range snapshot.IssueComments {
			c.Author = person(c.Author)
			frame.Comments = append(frame.Comments, replayVersion(&result.Comments, c))
		}
		for _, r := range snapshot.Reviews {
			r.Author = person(r.Author)
			frame.Reviews = append(frame.Reviews, replayVersion(&result.Reviews, r))
		}
		for _, r := range snapshot.ReviewComments {
			r.Author = person(r.Author)
			frame.Roots = append(frame.Roots, replayVersion(&result.Roots, r))
		}
		if n := len(result.Frames); n > 0 {
			last := result.Frames[n-1]
			if snapshot.Reviews == nil {
				frame.Reviews, frame.Roots = last.Reviews, last.Roots
			}
			if slices.Equal(last.Comments, frame.Comments) && slices.Equal(last.Reviews, frame.Reviews) && slices.Equal(last.Roots, frame.Roots) {
				return
			}
		}
		result.Frames = append(result.Frames, frame)
	}
	if first := records[0].Snapshot; !result.TriggerAt.IsZero() && !first.ObservedAt.Before(result.TriggerAt) {
		// Retention kept only later captures: the state before the trigger is
		// what already existed then.
		before := first
		before.IssueComments = slices.DeleteFunc(slices.Clone(first.IssueComments), func(c reviewprovider.IssueComment) bool { return !c.UpdatedAt.Before(result.TriggerAt) })
		before.Reviews = slices.DeleteFunc(slices.Clone(first.Reviews), func(r reviewprovider.HostedReview) bool { return !r.SubmittedAt.Before(result.TriggerAt) })
		before.ReviewComments = slices.DeleteFunc(slices.Clone(first.ReviewComments), func(r reviewprovider.ReviewComment) bool { return !r.UpdatedAt.Before(result.TriggerAt) })
		add(before, result.TriggerAt.Add(-time.Second))
	}
	for _, record := range records {
		add(record.Snapshot, record.Snapshot.ObservedAt)
	}
	// Keep the last poll even when nothing changed: time alone can settle a lane.
	if last := records[len(records)-1].Snapshot.ObservedAt; result.Frames[len(result.Frames)-1].At.Before(last) {
		final := result.Frames[len(result.Frames)-1]
		final.At = last
		result.Frames = append(result.Frames, final)
	}
	live := replayLiveResult{State: facts.State, Reason: facts.Reason, Private: replayWords(facts.Anchor.Repository + " " + records[0].PostingActor.Login)}
	if facts.Evidence != nil {
		live.Findings = len(facts.Evidence.Capture.Review.Findings)
	}
	return result, live
}

func replayVersion[T any](versions *[]T, value T) int {
	for i := range *versions {
		if reflect.DeepEqual((*versions)[i], value) {
			return i
		}
	}
	*versions = append(*versions, value)
	return len(*versions) - 1
}

// withoutSettledHistory drops what every poll returned unchanged, which is most
// of a long pull request, as far as the outcome stays the same.
func withoutSettledHistory(in replayRecording, same func(replayRecording) bool) replayRecording {
	settled := []string{}
	in.each(func(key string, seen int) {
		if seen == len(in.Frames) && key != fmt.Sprint("comment ", in.QueryID) {
			settled = append(settled, key)
		}
	})
	best := in
	for size := len(settled); size > 0; size /= 2 {
		for at := 0; at < len(settled); {
			end := min(at+size, len(settled))
			if next := best.without(settled[at:end]); same(next) {
				best, settled = next, slices.Delete(settled, at, end)
			} else {
				at = end
			}
		}
	}
	return best
}

// each reports every version of every item and how many frames show it.
func (r replayRecording) each(visit func(key string, frames int)) {
	comments, reviews, roots := map[int]int{}, map[int]int{}, map[int]int{}
	for _, frame := range r.Frames {
		for _, i := range frame.Comments {
			comments[i]++
		}
		for _, i := range frame.Reviews {
			reviews[i]++
		}
		for _, i := range frame.Roots {
			roots[i]++
		}
	}
	for i := range r.Comments {
		visit(fmt.Sprint("comment ", r.Comments[i].ID), comments[i])
	}
	for i := range r.Reviews {
		visit(fmt.Sprint("review ", r.Reviews[i].ID), reviews[i])
	}
	for i := range r.Roots {
		visit(fmt.Sprint("root ", r.Roots[i].ID), roots[i])
	}
}

func (r replayRecording) without(keys []string) replayRecording {
	out := r
	out.Comments, out.Reviews, out.Roots, out.Frames = nil, nil, nil, nil
	for _, frame := range r.Frames {
		next := replayFrame{At: frame.At}
		for _, i := range frame.Comments {
			if !slices.Contains(keys, fmt.Sprint("comment ", r.Comments[i].ID)) {
				next.Comments = append(next.Comments, replayVersion(&out.Comments, r.Comments[i]))
			}
		}
		for _, i := range frame.Reviews {
			if !slices.Contains(keys, fmt.Sprint("review ", r.Reviews[i].ID)) {
				next.Reviews = append(next.Reviews, replayVersion(&out.Reviews, r.Reviews[i]))
			}
		}
		for _, i := range frame.Roots {
			if !slices.Contains(keys, fmt.Sprint("root ", r.Roots[i].ID)) {
				next.Roots = append(next.Roots, replayVersion(&out.Roots, r.Roots[i]))
			}
		}
		out.Frames = append(out.Frames, next)
	}
	return out
}

// replayScrubber replaces reviewed content and keeps the provider's layout:
// punctuation, markup, line numbers, and words the reader itself looks for or
// CodeRabbit repeats across unrelated pull requests. A word always becomes the
// same made-up word, so paths and titles still agree with each other.
type replayScrubber struct {
	salt     []byte
	reader   map[string]bool
	template map[string]bool
	private  map[string]bool
	ids      map[string]string
}

var (
	replayPlaceholder = `\{\{(?:operation|attempt|(?:head|base)(?::[0-9]+)?)\}\}`
	replayToken       = regexp.MustCompile(replayPlaceholder +
		`|&#?[A-Za-z0-9]+;` +
		`|[A-Za-z0-9+/_-]{100,}={0,2}` +
		`|\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b` +
		`|\b[0-9a-f]{5,64}\b` +
		`|[\p{L}\p{N}]+`)
	replaySentence   = regexp.MustCompile(`[\p{L}\p{N}'’` + "`" + `]+(?:[,;:.]? [\p{L}\p{N}'’/&;` + "`" + `-]+){5,}`)
	replayDigits     = regexp.MustCompile(`^[0-9]+$`)
	replayHex        = regexp.MustCompile(`^[0-9a-f]{5,64}$`)
	replayCommitName = regexp.MustCompile(`\b[0-9a-f]{5,40}\b`)
	replayShortHash  = regexp.MustCompile(`\b[0-9a-f]{7,}\b`)
	replayNumbers    = regexp.MustCompile(`[0-9]+`)
	replayHTMLTagged = regexp.MustCompile(`</?(details|summary|blockquote|strong|em|code|br|div|su[bp]|picture|source|img|a|table|t[rdh]|ul|ol|li|p|d[dl])(?:\s[^<>]*)?>`)
)

func newReplayScrubber(t *testing.T, templatePath string, private []string) *replayScrubber {
	t.Helper()
	s := &replayScrubber{salt: make([]byte, 32), reader: replayReaderWords(t), template: map[string]bool{}, private: map[string]bool{}, ids: map[string]string{}}
	if _, err := rand.Read(s.salt); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := json.Unmarshal(raw, &lines); err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		s.template[line] = true
	}
	for _, word := range private {
		// FireController's own command markers carry its name.
		if word = strings.ToLower(word); word != "firecontroller" {
			s.private[word] = true
		}
	}
	return s
}

// replayReaderWords are the words in the provider reader's own source strings,
// alone and three in a row.
func replayReaderWords(t *testing.T) map[string]bool {
	t.Helper()
	words := map[string]bool{}
	for _, word := range strings.Split(replayPosterLogin, "-") {
		words[word] = true
	}
	paths, err := filepath.Glob("../reviewprovider/*.go")
	if err != nil || len(paths) == 0 {
		t.Fatal("provider reader source", err)
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				if text, err := strconv.Unquote(literal.Value); err == nil {
					literal := replayWords(strings.ToLower(text))
					for i, word := range literal {
						words[word] = true
						if i+3 <= len(literal) {
							words[strings.Join(literal[i:i+3], " ")] = true
						}
					}
				}
			}
			return true
		})
	}
	return words
}

func (s *replayScrubber) mac(text string) []byte {
	h := hmac.New(sha256.New, s.salt)
	h.Write([]byte(text))
	return h.Sum(nil)
}

// hash keeps the length of a hex name, and keeps an abbreviated commit an
// abbreviation of the same invented commit.
func (s *replayScrubber) hash(text string) string {
	out := make([]byte, len(text))
	for i := range text {
		out[i] = hex.EncodeToString(s.mac("hash" + text[:i+1]))[0]
	}
	return string(out)
}

func (s *replayScrubber) word(text string) string {
	sum := s.mac("word" + strings.ToLower(text))
	out := []byte{'z'}
	for _, b := range sum[:7] {
		out = append(out, 'a'+b%16)
	}
	switch {
	case text == strings.ToUpper(text):
		return strings.ToUpper(string(out))
	case unicode.IsUpper([]rune(text)[0]):
		return "Z" + string(out[1:])
	}
	return string(out)
}

func replaceTokens(line string, replace func(at int, token string) string) string {
	out, from := strings.Builder{}, 0
	for _, span := range replayToken.FindAllStringIndex(line, -1) {
		out.WriteString(line[from:span[0]])
		out.WriteString(replace(span[0], line[span[0]:span[1]]))
		from = span[1]
	}
	return out.String() + line[from:]
}

// replayMarkerName is a marker the reader searches for by name. A finding that
// writes about one keeps it, or the recording would hide what broke the reader.
var replayMarkerName = regexp.MustCompile(`\b(?:cr-comment|actionable-inline)\b`)

// reviewedText returns the words of a line that belong to a sentence, other
// than three in a row the reader itself looks for and its marker names.
func (s *replayScrubber) reviewedText(line string) map[int]bool {
	reviewed := map[int]bool{}
	for _, span := range replaySentence.FindAllStringIndex(line, -1) {
		words := replayWord.FindAllStringIndex(line[span[0]:span[1]], -1)
		for _, word := range words {
			reviewed[span[0]+word[0]] = true
		}
		for i := 0; i+3 <= len(words); i++ {
			phrase := strings.ToLower(strings.Join(replayWords(line[span[0]+words[i][0]:span[0]+words[i+2][1]]), " "))
			if s.reader[phrase] {
				for _, word := range words[i : i+3] {
					delete(reviewed, span[0]+word[0])
				}
			}
		}
	}
	for _, name := range replayMarkerName.FindAllStringIndex(line, -1) {
		for at := name[0]; at < name[1]; at++ {
			delete(reviewed, at)
		}
	}
	return reviewed
}

func (s *replayScrubber) text(body string) string {
	lines := strings.SplitAfter(body, "\n")
	for i, line := range lines {
		normal := replayNumbers.ReplaceAllString(replayShortHash.ReplaceAllStringFunc(strings.TrimSpace(line), func(h string) string {
			if strings.ContainsAny(h, "0123456789") && strings.ContainsAny(h, "abcdef") {
				return "h"
			}
			return h
		}), "0")
		template := s.template[normal] && !strings.HasPrefix(normal, "@") && !strings.Contains(normal, "by @")
		tags := map[string]bool{}
		for _, tag := range replayHTMLTagged.FindAllStringSubmatch(line, -1) {
			tags[tag[1]] = true
		}
		// A sentence is reviewed text even where it uses the reader's words.
		reviewed := s.reviewedText(line)
		lines[i] = replaceTokens(line, func(at int, word string) string {
			lower := strings.ToLower(word)
			switch {
			case strings.HasPrefix(word, "{{"), strings.HasPrefix(word, "&"):
				return word
			case replayDigits.MatchString(word):
				if len(word) < 8 {
					return word
				}
				if id, ok := s.ids[word]; ok {
					return id
				}
				return "1" + strconv.FormatUint(uint64(s.mac(word)[0])*1000+uint64(s.mac(word)[1]), 10)
			case len(word) == 36 && strings.Count(word, "-") == 4 && !strings.ContainsAny(word, "ghijklmnopqrstuvwxyz"):
				h := s.hash(strings.ReplaceAll(word, "-", ""))
				return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:]
			case replayHex.MatchString(word) && strings.ContainsAny(word, "0123456789"):
				return s.hash(word)
			case len(word) >= 100:
				return hex.EncodeToString(s.mac(word))
			case !s.private[lower] && (len(word) <= 2 || template || (s.reader[lower] || tags[lower]) && !reviewed[at]):
				return word
			}
			return s.word(word)
		})
	}
	return strings.Join(lines, "")
}

func (s *replayScrubber) recording(in replayRecording) replayRecording {
	seen := map[int64]bool{in.QueryID: true, in.TriggerID: true}
	for _, c := range in.Comments {
		seen[c.ID] = true
	}
	for _, r := range in.Reviews {
		seen[r.ID] = true
	}
	for _, r := range in.Roots {
		seen[r.ID], seen[r.ReviewID], seen[r.InReplyToID] = true, true, true
	}
	if in.Check != nil {
		seen[in.Check.ID] = true
	}
	delete(seen, 0)
	// Renumber in order: only the order of provider IDs carries meaning.
	for i, id := range slices.Sorted(maps.Keys(seen)) {
		s.ids[strconv.FormatInt(id, 10)] = strconv.Itoa(1000 + i)
	}
	id := func(old int64) int64 {
		next, _ := strconv.ParseInt(cmp.Or(s.ids[strconv.FormatInt(old, 10)], "0"), 10, 64)
		return next
	}
	out := in
	out.QueryID, out.TriggerID = id(in.QueryID), id(in.TriggerID)
	if in.Check != nil {
		check := *in.Check
		check.ID = id(check.ID)
		out.Check = &check
	}
	out.Comments = slices.Clone(in.Comments)
	for i := range out.Comments {
		c := &out.Comments[i]
		c.Body = s.text(c.Body)
		c.ID = id(c.ID)
	}
	out.Reviews = slices.Clone(in.Reviews)
	for i := range out.Reviews {
		r := &out.Reviews[i]
		r.ID, r.Body, r.HeadSHA = id(r.ID), s.text(r.Body), s.text(r.HeadSHA)
	}
	out.Roots = slices.Clone(in.Roots)
	for i := range out.Roots {
		r := &out.Roots[i]
		r.ID, r.ReviewID, r.InReplyToID = id(r.ID), id(r.ReviewID), id(r.InReplyToID)
		r.Body, r.Path, r.HeadSHA, r.OriginalHeadSHA = s.text(r.Body), s.text(r.Path), s.text(r.HeadSHA), s.text(r.OriginalHeadSHA)
	}
	return out
}
