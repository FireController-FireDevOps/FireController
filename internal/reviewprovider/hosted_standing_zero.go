package reviewprovider

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HostedStandingZero is the explicit zero inventory published in a mutable
// standing comment, paired with its attributable finished-command reply.
// It does not invent a GitHub review, publication ID or provider attempt ID.
type HostedStandingZero struct {
	Summary, Acknowledgement        IssueComment
	ProviderRunID, HeadSHA, BaseSHA string
	SelectedFiles, IgnoredFiles     int64
	selectedPaths                   map[string]bool
	// Architecture lists the PR-level architecture findings of the run's
	// Security Architecture Review section; the diff itself has none.
	Architecture []ArchitectureFinding
}

var standingRunID = regexp.MustCompile("^- \\*\\*Run ID\\*\\*: `(" + publicationUUID + ")`$")

// Icons are presentation only. Match the two observed closed picture shapes,
// never generic HTML stripping, and never fetch or trust the asset URL.
const standingPicture = `<picture>(?:<source media="\(prefers-color-scheme: dark\)" srcset="https://[^"<>\s]+">)?<img src="https://[^"<>\s]+" width="[1-9][0-9]{0,2}" height="[1-9][0-9]{0,2}" align="absmiddle" alt=""></picture>`

var standingSelected = regexp.MustCompile(`^<summary><strong>(?:📒|` + standingPicture + `) Files selected for processing: (0|[1-9][0-9]{0,4})</strong></summary>$`)
var standingIgnored = regexp.MustCompile(`^<summary><strong>(?:⛔|` + standingPicture + `) Files ignored due to path filters: (0|[1-9][0-9]{0,4})</strong></summary>$`)
var standingNoReviewable = regexp.MustCompile(`^<summary><strong>(?:💤|` + standingPicture + `) Files with no reviewable changes: (0|[1-9][0-9]{0,4})</strong></summary>$`)
var standingFile = regexp.MustCompile("^\\* `([^`]+)`$")
var standingIgnoredFile = regexp.MustCompile("^\\* `([^`]+)` is excluded by `[^`\\r\\n]+`(?:, `[^`\\r\\n]+`)*$")

// Since late November 2026 CodeRabbit marks a review whose path filters
// excluded changed files: the coverage gains "pathFiltersExcludedFiles":true
// and the Merge Risk label ends " · assessed changes only". The excluded files
// are the ones Recent review info lists as ignored, so the pair is accepted
// only together and only with a non-empty ignored list. The root layout's label
// never carries the suffix (FireMUD #3691), so there the flag stands alone.
var standingCoverage = regexp.MustCompile(`^<!-- final_review_risk_coverage:\{"sourceCommitId":"([a-f0-9]{40})","coveredCommitId":"([a-f0-9]{40})","kind":"reviewed"(,"pathFiltersExcludedFiles":true)?\} -->$`)
var standingAckInvocation = regexp.MustCompile(`^<!-- CodeRabbit review command invocation: v2:[a-f0-9]{64} -->$`)
var standingAvailability = regexp.MustCompile(`^\*\*Included review availability:\*\* This review used your included allowance\. Your plan provides up to [1-9][0-9]{0,4} included reviews? per hour; (0|[1-9][0-9]{0,4}) remain after this review\.$`)
var standingConfigurationLink = regexp.MustCompile(`^\[([^\[\]\r\n]+)\]\((?:<([^<>\r\n]+)>|([^()<>\r\n]+))\)$`)
var standingFindingClaim = regexp.MustCompile(`(?i)\b(?:comments?|findings?)\s*[:(]\s*[0-9]`)
var standingRiskLabel = regexp.MustCompile(`^<summary><strong>Merge Risk:</strong> <strong>(?:🔵 Low|⚪ Minimal|🟡 Moderate|` + standingPicture + ` (?:Low|Minimal|Moderate))</strong> · (?:up to|previous review) <code>([a-f0-9]{5})</code>( · assessed changes only)?</summary>$`)

const standingRecentStart = "<!-- recent_review_start -->"
const standingRecentEnd = "<!-- recent_review_end -->"
const standingStatusStart = "<!-- recent_review_status_start -->"
const standingStatusEnd = "<!-- recent_review_status_end -->"

func standingZeroClaim(line string) bool {
	return line == "No actionable comments were generated in the recent review. 🎉" || line == "No actionable comments were generated in the recent review."
}

var standingRootRiskLabel = regexp.MustCompile("^\\*\\*Merge Risk:\\*\\* \\*\\*(?:🔵 Low|⚪ Minimal|🟡 Moderate|Low|Minimal|Moderate)\\*\\* · up to `([a-f0-9]{5}|[a-f0-9]{40})`$")

var standingAssessedCommit = regexp.MustCompile("^Assessed commit \x60([a-f0-9]{12})\x60[.]$")

type standingRiskParser struct {
	root             bool
	detailedLabel    bool
	assessedCommit   string
	phase            int
	prefix, coverage string
	complete         bool
	bodyBreak        bool
	assessedOnly     bool
}

func (p *standingRiskParser) owner() string {
	if p.root {
		return ""
	}
	return "details/dl/dd"
}

// line tracks the details envelope and the root Markdown variant.
// Returning handled skips tokenizing an authorized protocol comment, while
// arbitrary comments, nested markup and code retain the scanner's visibility.
func (p *standingRiskParser) line(line string, stack []string) (handled, ok bool) {
	if line == "" {
		return false, true
	}
	ancestry := strings.Join(stack, "/")
	// The explicit details presentation has one assessed commit and one
	// label, consumed before coverage. Do not let additional declarations
	// fall through as assessment prose or ordinary hidden comments.
	if p.detailedLabel && p.phase >= 4 && p.phase <= 6 {
		if strings.Contains(line, "final_review_risk_label") || strings.HasPrefix(line, "**Merge Risk:**") || strings.HasPrefix(line, "<summary><strong>Merge Risk:") {
			return false, false
		}
		if strings.HasPrefix(line, "Assessed commit ") && (p.phase != 4 || p.assessedCommit != "") {
			return false, false
		}
	}
	if strings.HasPrefix(line, "<!-- final_review_risk_coverage:") {
		proof := standingCoverage.FindStringSubmatch(line)
		if p.phase != 5 || ancestry != p.owner() || proof == nil || !strings.HasPrefix(proof[1], p.prefix) || proof[1] != proof[2] || !p.root && (proof[3] != "") != p.assessedOnly {
			return false, false
		}
		p.coverage, p.phase = line, 6
		return true, true
	}
	if line == "<!-- final_review_risk_start -->" {
		if p.detailedLabel || p.phase != 4 || ancestry != "details/dl/dd" || p.complete {
			return false, false
		}
		p.phase = 5
		return true, true
	}
	if line == "<!-- final_review_risk_end -->" {
		if p.phase != 6 || ancestry != p.owner() {
			return false, false
		}
		if p.root {
			p.root, p.complete, p.phase = false, true, 0
			return true, true
		}
		p.phase = 7
		return true, true
	}
	if strings.Contains(line, "final_review_risk_start") || strings.Contains(line, "final_review_risk_end") {
		return false, false
	}
	switch p.phase {
	case 1:
		label := standingRiskLabel.FindStringSubmatch(line)
		if ancestry == "details" && label != nil {
			p.prefix, p.phase, p.assessedOnly = label[1], 2, label[2] != ""
		} else if ancestry == "details" && line == "<summary><strong>Risk details</strong></summary>" {
			p.detailedLabel, p.phase = true, 2
		} else {
			p.phase = 0
		}
	case 2:
		if ancestry == "details" && line == "<dl>" {
			p.phase = 3
		} else {
			p.phase = 0
		}
	case 3:
		if ancestry == "details/dl" && line == "<dd>" {
			p.phase = 4
		} else {
			p.phase = 0
		}
	case 4:
		if ancestry == "details/dl/dd" && line == "<br>" && !p.bodyBreak {
			p.bodyBreak = true
			return true, true
		}
		if p.detailedLabel && ancestry == "details/dl/dd" && p.bodyBreak && p.assessedCommit == "" {
			if assessed := standingAssessedCommit.FindStringSubmatch(line); assessed != nil {
				p.assessedCommit = assessed[1]
				return true, true
			}
		}
		p.phase = 0
	case 5, 6:
		if p.root != (ancestry == "") {
			return false, false
		}
	case 7:
		if ancestry != "details/dl/dd" || line != "</dd>" {
			return false, false
		}
		p.phase = 8
	case 8:
		if ancestry != "details/dl" || line != "</dl>" {
			return false, false
		}
		p.phase = 9
	case 9:
		if ancestry != "details" || line != "</details>" {
			return false, false
		}
		p.phase, p.complete = 0, true
	}
	if !p.root && ancestry == "" && line == "<details>" {
		p.phase, p.prefix, p.bodyBreak, p.assessedOnly = 1, "", false, false
		p.detailedLabel, p.assessedCommit = false, ""
	}
	return false, true
}

// Only this explicitly historical report is recognized as narrative. Counts
// are bounded and must reconcile; the report supplies no current inventory or
// comparison proof. Unknown wording, nonzero routes and current claims retain
// the global finding guard.
var standingHistoricalCheckpoint = regexp.MustCompile(`^The latest reported Hosted review checkpoint lists (0|[1-9][0-9]{0,2}) accepted findings: (0|[1-9][0-9]{0,2}) minor and (0|[1-9][0-9]{0,2}) trivial, with (0|[1-9][0-9]{0,2}) major and 0 routed\. Finding details and current review findings are not available\.$`)

func standingHistoricalCheckpointLine(line string) bool {
	counts := standingHistoricalCheckpoint.FindStringSubmatch(line)
	if counts == nil {
		return false
	}
	var values [4]int
	for i := range values {
		values[i], _ = strconv.Atoi(counts[i+1]) // The bounded decimal grammar cannot overflow.
	}
	return values[0] <= 100 && values[0] == values[1]+values[2]+values[3]
}

// This parser observes the existing visibility/HTML scanner; it never removes
// or hides text. It recognizes one closed, root walkthrough Summary envelope
// with one generated release-notes region. Only a complete envelope can exempt
// its one standalone historical checkpoint line from the numeric-claim guard.
// All other lines, including other claims in that same region, remain guarded.
type standingHistoricalParser struct {
	phase, claimLine         int
	seen, invalid, bodyBreak bool
}

func (p *standingHistoricalParser) line(line string, stack []string, index int, inRecent bool) {
	if line == "" {
		return
	}
	ancestry := strings.Join(stack, "/")
	const releaseStart = "<!-- This is an auto-generated comment: release notes by coderabbit.ai -->"
	const releaseEnd = "<!-- end of auto-generated comment: release notes by coderabbit.ai -->"
	switch line {
	case "<!-- walkthrough_start -->":
		if p.seen || inRecent || ancestry != "" {
			p.invalid = true
		}
		p.seen, p.phase = true, 1
		return
	case "<!-- walkthrough_end -->":
		if p.phase != 10 || inRecent || ancestry != "" {
			p.invalid = true
		}
		p.phase = 11
		return
	case releaseStart:
		if p.phase != 5 || inRecent || ancestry != "details/dl/dd" {
			p.invalid = true
		}
		p.phase = 6
		return
	case releaseEnd:
		if p.phase != 6 || inRecent || ancestry != "details/dl/dd" {
			p.invalid = true
		}
		p.phase = 7
		return
	}
	if strings.Contains(line, "<!-- walkthrough_") || strings.Contains(line, "release notes by coderabbit.ai") {
		p.invalid = true
	}
	if p.phase == 0 || p.phase == 11 {
		return
	}
	if inRecent {
		p.invalid = true
		return
	}
	switch p.phase {
	case 1:
		if ancestry != "" || line != "<details>" {
			p.invalid = true
		}
		p.phase = 2
	case 2:
		if ancestry != "details" || line != "<summary><strong>Summary</strong></summary>" {
			p.invalid = true
		}
		p.phase = 3
	case 3:
		if ancestry != "details" || line != "<dl>" {
			p.invalid = true
		}
		p.phase = 4
	case 4:
		if ancestry != "details/dl" || line != "<dd>" {
			p.invalid = true
		}
		p.phase = 5
	case 5:
		if ancestry != "details/dl/dd" || line != "<br>" || p.bodyBreak {
			p.invalid = true
		}
		p.bodyBreak = true
	case 6:
		if ancestry != "details/dl/dd" {
			p.invalid = true
		}
		if standingHistoricalCheckpointLine(line) {
			if p.claimLine != 0 {
				p.invalid = true
			}
			p.claimLine = index + 1
		}
	case 7:
		if ancestry == "details/dl/dd" && line == "</dd>" {
			p.phase = 8
		}
	case 8:
		if ancestry != "details/dl" || line != "</dl>" {
			p.invalid = true
		}
		p.phase = 9
	case 9:
		if ancestry != "details" || line != "</details>" {
			p.invalid = true
		}
		p.phase = 10
	case 10:
		p.invalid = true
	}
}

// The exact opening lines establish the root details/dl/dd as the owner.
// Observe every actual closing token, not just ancestry at line boundaries:
// </dd><dd> must not replace that owner while preserving the same tag path.
// Only the three standalone final closing lines may pop its original frames.
func (p *standingHistoricalParser) close(depth int) {
	if p.phase < 5 || p.phase > 10 || depth > 3 {
		return
	}
	if !(p.phase == 8 && depth == 3 || p.phase == 9 && depth == 2 || p.phase == 10 && depth == 1) {
		p.invalid = true
	}
}

func (p *standingHistoricalParser) allows(index int) bool {
	return !p.invalid && p.phase == 11 && p.claimLine == index+1
}

type standingSection uint8

const (
	recentReview standingSection = iota
	pairedArchitecture
)

// standingSections reads visible protocol lines and their labelled Merge
// Risk coverage together. Examples and nested text cannot supply either.
func standingSections(body string, historical *standingHistoricalParser, want standingSection) (section []string, coverage string, statusZero, ok bool) {
	var stack []string
	var fence byte
	fenceLength := 0
	comment, inRecent := false, false
	inStatus, statusSeen, statusClaim := false, false, false
	starts, ends := 0, 0
	risk := standingRiskParser{}
	lines := strings.Split(body, "\n")
	for index := 0; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		// A separately published status is proof only at its exact visible root
		// position. Inside it, no markup, example or extra claim is skippable.
		if inStatus {
			switch {
			case line == "":
			case (standingZeroClaim(line) || line == standingArchitectureStatus) && !statusClaim:
				statusClaim = true
			case line == standingStatusEnd && statusClaim:
				inStatus, statusZero = false, true
			default:
				return nil, "", false, false
			}
			continue
		}
		if want == recentReview && inRecent && line != standingRecentEnd {
			section = append(section, line)
		}
		if fence != 0 {
			n := 0
			for n < len(trimmed) && trimmed[n] == fence {
				n++
			}
			if indent <= 3 && n >= fenceLength && strings.TrimSpace(trimmed[n:]) == "" {
				fence = 0
			}
			continue
		}
		pre := len(stack) > 0 && stack[len(stack)-1] == "pre"
		if !comment && !pre {
			if indent > 3 || strings.HasPrefix(trimmed, "\t") || strings.HasPrefix(trimmed, ">") {
				continue
			}
			if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
				n := 0
				for n < len(trimmed) && trimmed[n] == trimmed[0] {
					n++
				}
				if n >= 3 {
					fence, fenceLength = trimmed[0], n
					continue
				}
			}
		}
		// CodeRabbit publishes the architecture list at the root or inside
		// its details panel. Ignore the expanded duplicate in a nested panel.
		if want == pairedArchitecture && risk.complete && !comment && !pre &&
			(len(stack) == 0 || strings.Join(stack, "/") == "details/dl/dd") {
			section = append(section, line)
		}
		if historical != nil && !comment && !pre {
			historical.line(line, stack, index, inRecent)
		}
		if !comment && len(stack) == 0 {
			switch {
			case line == "<!-- final_review_risk_start -->":
				// The root format puts its label in a three-line comment.
				// Require the coverage record immediately after that label.
				if inRecent || risk.complete || risk.phase != 0 || index+4 >= len(lines) ||
					lines[index+1] != "<!-- final_review_risk_label" || lines[index+3] != "-->" ||
					!standingCoverage.MatchString(lines[index+4]) {
					return nil, "", false, false
				}
				label := standingRootRiskLabel.FindStringSubmatch(lines[index+2])
				if label == nil {
					return nil, "", false, false
				}
				risk = standingRiskParser{root: true, phase: 5, prefix: label[1]}
				index += 3
				continue
			case line == standingStatusStart:
				if risk.root || inRecent || statusSeen {
					return nil, "", false, false
				}
				inStatus, statusSeen = true, true
				continue
			case strings.Contains(line, "recent_review_status_start") || strings.Contains(line, "recent_review_status_end"):
				return nil, "", false, false
			case line == standingRecentStart:
				starts++
				if risk.root || inRecent || starts != 1 {
					return nil, "", false, false
				}
				inRecent = true
				continue
			case line == standingRecentEnd:
				ends++
				if !inRecent || ends != 1 {
					return nil, "", false, false
				}
				inRecent = false
				continue
			case strings.Contains(line, "recent_review_start") || strings.Contains(line, "recent_review_end"):
				return nil, "", false, false
			}
		}
		if !comment && !pre && !inRecent {
			// A newer observed presentation puts the existing complete label
			// inside one explicit root Risk details panel. Require the panel,
			// its assessed-commit line, the full label and contiguous coverage
			// to agree; this adds no alternative evidence or hidden grammar.
			if line == "<!-- final_review_risk_start -->" && risk.detailedLabel {
				if risk.complete || risk.phase != 4 || !risk.bodyBreak || risk.assessedCommit == "" ||
					strings.Join(stack, "/") != "details/dl/dd" || index+4 >= len(lines) ||
					lines[index+1] != "<!-- final_review_risk_label" || lines[index+3] != "-->" {
					return nil, "", false, false
				}
				label := standingRootRiskLabel.FindStringSubmatch(lines[index+2])
				proof := standingCoverage.FindStringSubmatch(lines[index+4])
				if label == nil || len(label[1]) != 40 || !strings.HasPrefix(label[1], risk.assessedCommit) ||
					proof == nil || proof[1] != label[1] || proof[2] != label[1] || proof[3] != "" {
					return nil, "", false, false
				}
				risk.prefix, risk.phase = label[1], 5
				index += 3
				continue
			}
			// Use the scanner's visible line to reject competing declarations;
			// only the original, exact line can establish a supported proof.
			if risk.detailedLabel && risk.phase >= 4 && risk.phase <= 6 && trimmed != line {
				if strings.HasPrefix(trimmed, "Assessed commit ") ||
					strings.HasPrefix(trimmed, "**Merge Risk:**") ||
					strings.HasPrefix(trimmed, "<summary><strong>Merge Risk:") ||
					strings.HasPrefix(trimmed, "<!-- final_review_risk_coverage:") {
					return nil, "", false, false
				}
			}
			handled, valid := risk.line(line, stack)
			if !valid {
				return nil, "", false, false
			}
			if handled {
				continue
			}
		}
		// Inline code is literal text: `protos/<service>/` in a summary opens
		// no element (FireMUD #3585, 19 Dec 2026).
		for _, token := range hostedComparisonTokens.FindAllString(findingPreStructuralText(line), -1) {
			if comment {
				if token == "-->" {
					comment = false
				}
				continue
			}
			match := hostedComparisonTag.FindStringSubmatch(token)
			pre = len(stack) > 0 && stack[len(stack)-1] == "pre"
			if pre && (match == nil || strings.ToLower(match[1]) != "pre" || !strings.HasPrefix(token, "</")) {
				continue
			}
			if token == "<!--" {
				comment = true
				continue
			}
			if token == "-->" {
				return nil, "", false, false
			}
			if match == nil {
				continue
			}
			tag := strings.ToLower(match[1])
			closing := strings.HasPrefix(token, "</")
			if hostedComparisonVoid(tag) {
				if closing {
					return nil, "", false, false
				}
				continue
			}
			if closing {
				if len(stack) == 0 || stack[len(stack)-1] != tag {
					return nil, "", false, false
				}
				if historical != nil {
					historical.close(len(stack))
				}
				stack = stack[:len(stack)-1]
			} else if !strings.HasSuffix(token, "/>") {
				stack = append(stack, tag)
			}
		}
	}
	// A marked Review info batch already supplies its own exact file list.
	// Its paired standing comment must carry only the risk proof here.
	sections := starts == 1 && ends == 1 && (risk.complete || !mergeRiskPresent(body))
	if want == pairedArchitecture {
		sections = starts == 0 && ends == 0 && risk.complete && !statusSeen
	}
	return section, risk.coverage, statusZero, sections && !inRecent && !inStatus && !comment && fence == 0 && len(stack) == 0
}

type standingRecentParser struct {
	lines         []string
	at            int
	bareSummaries bool
	compact       bool
}

func (p *standingRecentParser) take(want ...string) bool {
	for _, line := range want {
		if p.at >= len(p.lines) || p.lines[p.at] != line {
			return false
		}
		p.at++
	}
	return true
}

var standingDecoratedBlocks = map[string]*regexp.Regexp{
	"ℹ️ Recent review info": regexp.MustCompile(`^<summary><strong>` + standingPicture + ` Recent review info</strong></summary>$`),
	"⚙️ Run configuration":  regexp.MustCompile(`^<summary><strong>` + standingPicture + ` Run configuration</strong></summary>$`),
	"📥 Commits":             regexp.MustCompile(`^<summary><strong>` + standingPicture + ` Commits</strong></summary>$`),
}

// A generated summary may present its picture and label directly or wrap
// them in strong. Compare the same closed label and picture patterns in both
// cases. Do not strip arbitrary tags or modify the retained provider body.
func (p *standingRecentParser) summary(at int) string {
	line := p.lines[at]
	if !p.bareSummaries || strings.HasPrefix(line, "<summary><strong>") {
		return line
	}
	if content, open := strings.CutPrefix(line, "<summary>"); open {
		if content, closed := strings.CutSuffix(content, "</summary>"); closed {
			return "<summary><strong>" + content + "</strong></summary>"
		}
	}
	return line
}

func (p *standingRecentParser) block(label string) bool {
	return p.blockHeader(label) && p.openBody()
}

func (p *standingRecentParser) blockHeader(label string) bool {
	if !p.take("<details>") || p.at >= len(p.lines) {
		return false
	}
	line := p.summary(p.at)
	decorated := standingDecoratedBlocks[label]
	if line != "<summary><strong>"+label+"</strong></summary>" && (decorated == nil || !decorated.MatchString(line)) {
		return false
	}
	p.at++
	return true
}

func (p *standingRecentParser) openBody() bool {
	if p.compact {
		return true
	}
	if !p.take("<dl>", "<dd>") {
		return false
	}
	// The provider can place one presentation break before the body.
	p.take("<br>")
	return true
}

func (p *standingRecentParser) close() bool {
	if p.compact {
		return p.take("</details>")
	}
	return p.take("</dd>", "</dl>", "</details>")
}

func (p *standingRecentParser) files(pattern *regexp.Regexp, ignored bool, seen map[string]bool) (int64, bool) {
	if !p.take("<details>") || p.at >= len(p.lines) {
		return 0, false
	}
	match := pattern.FindStringSubmatch(p.summary(p.at))
	if match == nil {
		return 0, false
	}
	p.at++
	count, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || count > 10000 || !ignored && count == 0 || !p.openBody() {
		return 0, false
	}
	for range count {
		if p.at >= len(p.lines) {
			return 0, false
		}
		line := p.lines[p.at]
		p.at++
		file := standingFile.FindStringSubmatch(line)
		if ignored {
			file = standingIgnoredFile.FindStringSubmatch(line)
		}
		if file == nil || !validRepoPath(file[1]) || seen[file[1]] {
			return 0, false
		}
		seen[file[1]] = true
	}
	return count, p.close()
}

// This optional provider metadata is a counted subset of selected paths. It
// neither reduces SelectedFiles nor claims that every selected file was reviewed.
func (p *standingRecentParser) noReviewableFiles(selected map[string]bool) bool {
	if !p.take("<details>") || p.at >= len(p.lines) {
		return false
	}
	match := standingNoReviewable.FindStringSubmatch(p.summary(p.at))
	if match == nil {
		return false
	}
	p.at++
	count, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || count > 10000 || count > int64(len(selected)) || !p.openBody() {
		return false
	}
	seen := map[string]bool{}
	for p.at < len(p.lines) && p.lines[p.at] != "</dd>" {
		path, plain := strings.CutPrefix(p.lines[p.at], "* ")
		p.at++
		if !plain || !validRepoPath(path) || strings.TrimSpace(path) != path || strings.ContainsAny(path, "`<>[]*") || !selected[path] || seen[path] || int64(len(seen)) >= count {
			return false
		}
		seen[path] = true
	}
	return int64(len(seen)) == count && p.close()
}

// Structured source metadata cannot contradict the independently declared
// comparison head. It is not a substitute for comparison or completion proof.
func standingConfigurationHead(value, kind string) (string, bool) {
	match := standingConfigurationLink.FindStringSubmatch(value)
	if match == nil {
		return "", false
	}
	raw := match[2]
	if raw == "" {
		raw = match[3]
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", false
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) < 5 || parts[0] != "" || !validRepositorySelector(parts[1]+"/"+parts[2]) || parts[3] != kind || !validSHA(parts[4]) || parts[4] != strings.ToLower(parts[4]) {
		return "", false
	}
	if kind == "commit" {
		if len(parts) != 5 || len(match[1]) < 7 || !strings.HasPrefix(parts[4], match[1]) {
			return "", false
		}
	} else if kind != "blob" || len(parts) < 6 || !validRepoPath(strings.Join(parts[5:], "/")) {
		return "", false
	}
	return parts[4], true
}

func parseStandingZero(body string) (HostedStandingZero, bool) {
	return parseStandingMetadata(body, true)
}

// The same closed Recent-review-info grammar can prove comparison metadata for
// an independently positive publication. It never supplies zero inventory.
func parseStandingMetadata(body string, requireZero bool) (zero HostedStandingZero, ok bool) {
	if !validBody(body) {
		return zero, false
	}
	// Interpret section boundaries and the status claims with the same line endings.
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines, sound := findingLines(body)
	if !sound {
		return zero, false
	}
	var historical *standingHistoricalParser
	if requireZero {
		historical = &standingHistoricalParser{}
	}
	recent, coverage, statusZero, valid := standingSections(body, historical, recentReview)
	if !valid {
		return zero, false
	}
	if requireZero {
		for index, line := range lines {
			findingClaim := !line.hidden && (hasFindingMarker(line.text) ||
				strings.Contains(line.text, "Actionable comments posted") ||
				standingFindingClaim.MatchString(line.text) && !historical.allows(index))
			if findingClaim || standingActionableLayout(line) {
				return zero, false
			}
		}
	}
	p := standingRecentParser{bareSummaries: requireZero}
	for _, line := range recent {
		if line == "" {
			continue
		}
		if line != strings.TrimSpace(line) {
			return zero, false
		}
		p.lines = append(p.lines, line)
	}
	if len(p.lines) == 0 {
		return zero, false
	}
	inlineZero := standingZeroClaim(p.lines[0])
	// Since 12 Dec 2026 CodeRabbit can finish a run with no Merge Risk section
	// and no status line, only its architecture section (#165). Its label's
	// head then stands in for the risk coverage proof, and the missing zero
	// claim is read as zero: any review, thread or finding claim in the
	// trigger window still refuses the standing path.
	archHead, archLabelled := architectureRiskHead(body)
	architectureOnly := !mergeRiskPresent(body) && archLabelled && !strings.Contains(body, standingStatusStart)
	claimed := statusZero || inlineZero
	if statusZero && inlineZero || !requireZero && claimed || requireZero && !claimed && !architectureOnly {
		return zero, false
	}
	if inlineZero {
		p.at++
	}
	// The observed heading wrapper presents this complete metadata block only;
	// it cannot hide or replace any of the inventory or comparison grammar.
	heading := p.at < len(p.lines) && p.lines[p.at] == "<h6>"
	if heading {
		p.at++
	}
	if !p.blockHeader("ℹ️ Recent review info") || p.at >= len(p.lines) {
		return zero, false
	}
	// In a compact standing summary the four details bodies all omit dl/dd.
	// Choose once at the outer block so mixed wrappers cannot supply proof.
	const marker = "<!-- review_info_content -->"
	p.compact = requireZero && claimed && coverage != "" && (p.lines[p.at] == marker || p.lines[p.at] == "<details>")
	if !p.openBody() {
		return zero, false
	}
	// Optional provider presentation marker, accepted once at its observed
	// position only. It supplies no identity, scope or completion evidence.
	p.take(marker)
	if !p.block("⚙️ Run configuration") {
		return zero, false
	}
	prefixes := []string{"- **Configuration used**: ", "- **Review profile**: ", "- **Plan**: "}
	configurationCommit, configurationFile := "", ""
	if p.at < len(p.lines) && strings.HasPrefix(p.lines[p.at], "- **Source mode**: ") {
		// A second observed closed metadata grammar; never skip arbitrary lines
		// or finding sections while searching for the authoritative Run ID.
		if !p.take("- **Source mode**: Auto") {
			return zero, false
		}
		prefixes = []string{"- **Repository**: ", "- **Branch**: ", "- **File**: ", "- **Commit**: ", "- **Layers**: ", "- **Review profile**: ", "- **Plan**: "}
	}
	for _, prefix := range prefixes {
		if p.at >= len(p.lines) || !strings.HasPrefix(p.lines[p.at], prefix) {
			return zero, false
		}
		value := strings.TrimPrefix(p.lines[p.at], prefix)
		if !validPlainText(value, 1000) || strings.TrimSpace(value) == "" {
			return zero, false
		}
		switch prefix {
		case "- **Commit**: ":
			if configurationCommit, valid = standingConfigurationHead(value, "commit"); !valid {
				return zero, false
			}
		case "- **File**: ":
			if configurationFile, valid = standingConfigurationHead(value, "blob"); !valid {
				return zero, false
			}
		}
		p.at++
	}
	if p.at >= len(p.lines) {
		return zero, false
	}
	run := standingRunID.FindStringSubmatch(p.lines[p.at])
	if run == nil {
		return zero, false
	}
	p.at++
	zero.ProviderRunID = run[1]
	if !p.close() || !p.block("📥 Commits") || p.at >= len(p.lines) {
		return zero, false
	}
	comparison := hostedComparisonLine.FindStringSubmatch(p.lines[p.at])
	if comparison == nil {
		return zero, false
	}
	p.at++
	zero.BaseSHA, zero.HeadSHA = strings.Trim(comparison[1], "`"), strings.Trim(comparison[2], "`")
	if configurationCommit != "" && configurationCommit != zero.HeadSHA || configurationFile != "" && configurationFile != zero.HeadSHA {
		return zero, false
	}
	if !p.close() {
		return zero, false
	}
	ignored := map[string]bool{}
	// CodeRabbit omits the ignored-files block when there are no excluded
	// paths. Only the exact next selected header permits that omission; any
	// present or malformed ignored block still goes through strict validation.
	if !p.compact && (p.at+1 >= len(p.lines) || p.lines[p.at] != "<details>" || !standingSelected.MatchString(p.summary(p.at+1))) {
		if zero.IgnoredFiles, valid = p.files(standingIgnored, true, ignored); !valid {
			return zero, false
		}
	}
	selected := map[string]bool{}
	zero.selectedPaths = selected
	if zero.SelectedFiles, valid = p.files(standingSelected, false, selected); !valid {
		return zero, false
	}
	for path := range selected {
		if ignored[path] {
			return zero, false
		}
	}
	if !p.compact && p.at+1 < len(p.lines) && p.lines[p.at] == "<details>" && standingNoReviewable.MatchString(p.summary(p.at+1)) {
		if !p.noReviewableFiles(selected) {
			return zero, false
		}
	}
	if p.at < len(p.lines) && standingAvailability.MatchString(p.lines[p.at]) {
		p.at++
	}
	if !p.close() || heading && !p.take("</h6>") || p.at != len(p.lines) {
		return zero, false
	}
	if mergeRiskPresent(body) {
		proof := standingCoverage.FindStringSubmatch(coverage)
		if proof == nil || proof[1] != zero.HeadSHA || proof[2] != zero.HeadSHA || proof[3] != "" && zero.IgnoredFiles == 0 {
			return zero, false
		}
	} else if !archLabelled || !strings.HasPrefix(zero.HeadSHA, archHead) {
		return zero, false
	}
	// The architecture status line claims findings its section must list;
	// a readable section with findings is never dropped under a zero claim.
	architecture, present, readable := standingArchitecture(body)
	archStatus := strings.Contains(body, "\n"+standingArchitectureStatus+"\n")
	if !readable || archStatus && (!present || len(architecture) == 0) {
		return zero, false
	}
	zero.Architecture = architecture
	return zero, true
}

func standingActionableLayout(line findingLine) bool {
	if line.code || line.quote != 0 {
		return false
	}
	return line.text == "<!-- actionable-findings-layout:v1 -->" ||
		!line.hidden && line.text == "## Actionable comments"
}

func standingFinishedAck(body string) bool {
	return standingCommandReply(body, "✅ Action performed", "Full review finished.") ||
		standingCommandReply(body, "Action performed", "Full review finished.")
}

// Recognize closed provider reply envelopes without stripping arbitrary HTML.
func standingCommandReply(body, summary, outcome string) bool {
	if len(body) > githubMaxText {
		return false
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSuffix(line, "\r"); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 && lines[0] == "<!-- coderabbit-ai-generated:v1 -->" {
		lines = lines[1:]
	}
	if len(lines) < 6 || lines[0] != "<!-- This is an auto-generated reply by CodeRabbit -->" || !standingAckInvocation.MatchString(lines[1]) || lines[2] != "<details>" {
		return false
	}
	lines = lines[3:]
	if lines[0] == "<summary>"+summary+"</summary>" {
		lines = lines[1:]
	} else if len(lines) >= 3 && slices.Equal(lines[:3], []string{"<summary>", summary, "</summary>"}) {
		lines = lines[3:]
	} else {
		return false
	}
	// Only the observed closed envelopes are accepted. Generic HTML
	// removal could turn quoted examples or unknown outcomes into an ACK.
	if len(lines) >= 3 && lines[0] == "<dl>" && lines[1] == "<dd>" && lines[2] == "<br>" {
		return slices.Equal(lines[3:], []string{outcome, "</dd>", "</dl>", "</details>"})
	}
	return slices.Equal(lines, []string{outcome, "</details>"}) || slices.Equal(lines, []string{"<dl>", "<dd>", outcome, "</dd>", "</dl>", "</details>"})
}

// This single-snapshot resolver establishes inventory attribution only. Neither
// the acknowledgement nor the current Run ID proves that a mutable standing
// comment's Run ID changed from its prior body; retained baseline comparison is
// the caller's responsibility before granting review coverage.
func resolveStandingZero(snapshot HostedPublicationSnapshot, result HostedPublication, intent HostedTriggerIntent, provider Author, closing time.Time) HostedPublication {
	inside := func(at time.Time) bool {
		return at.After(result.Trigger.CreatedAt) && (closing.IsZero() || at.Before(closing))
	}
	// An eligible review or fresh provider thread is substantive or unknown
	// inventory. It cannot disappear into the standing zero-result path.
	for _, review := range snapshot.Reviews {
		if publicationActor(review.Author, provider) && (review.State == "pending" && review.HeadSHA == intent.HeadSHA || inside(review.SubmittedAt)) {
			return result
		}
	}
	for _, comment := range snapshot.ReviewComments {
		if publicationActor(comment.Author, provider) && (inside(comment.CreatedAt) || inside(comment.UpdatedAt)) {
			return result
		}
	}
	var summary *HostedStandingZero
	var ack *IssueComment
	for _, comment := range snapshot.IssueComments {
		if !publicationActor(comment.Author, provider) || !inside(comment.UpdatedAt) {
			continue
		}
		if parsed, ok := parseStandingZero(comment.Body); ok && parsed.HeadSHA == intent.HeadSHA {
			if summary != nil {
				result.State, result.Reason = "ambiguous", "conflicting_standing_zero_evidence"
				return result
			}
			parsed.Summary = comment
			summary = &parsed
		} else if inside(comment.CreatedAt) && standingFinishedAck(comment.Body) {
			if ack != nil {
				result.State, result.Reason = "ambiguous", "conflicting_standing_zero_evidence"
				return result
			}
			copy := comment
			ack = &copy
		} else {
			return result
		}
	}
	// CodeRabbit stopped replying to review commands after 9 Dec 2026 (the
	// last command acknowledgement seen on either repository), so a clean
	// run may now only update its standing summary. Without the reply, the
	// summary must have stayed unchanged for standingSettle before this
	// snapshot; the caller still requires its Run ID to be new against the
	// retained baseline. A reply that is present must still be exact.
	if summary == nil || ack == nil && (snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.Sub(summary.Summary.UpdatedAt) < standingSettle) {
		return result
	}
	for _, comment := range snapshot.IssueComments {
		if comment.ID == summary.Summary.ID || !publicationActor(comment.Author, provider) {
			continue
		}
		if older, ok := parseStandingZero(comment.Body); ok && older.ProviderRunID == summary.ProviderRunID {
			result.State, result.Reason = "ambiguous", "conflicting_standing_zero_evidence"
			return result
		}
	}
	result.StandingZero = summary
	result.State, result.Reason, result.FinishedAt = "attributed", "standing_zero_inventory_attributed", summary.Summary.UpdatedAt
	if ack != nil {
		summary.Acknowledgement = *ack
		result.FinishedAt = ack.UpdatedAt
	}
	// CodeRabbit may finish its command reply before updating the standing
	// inventory. Both must independently fall inside this trigger's window;
	// their relative edit order does not invalidate the final exact-run proof.
	if summary.Summary.UpdatedAt.After(result.FinishedAt) {
		result.FinishedAt = summary.Summary.UpdatedAt
	}
	return result
}

// A clean run's standing summary without a command reply must have been
// unchanged for this long when observed.
const standingSettle = 2 * time.Minute

// HostedStandingSettle is how long a standing summary must stay unchanged
// before it proves a clean run without a command reply.
const HostedStandingSettle = standingSettle

func validStandingZero(z *HostedStandingZero) bool {
	if z == nil {
		return false
	}
	if z.Summary.ID <= 0 || !publicationValidActor(z.Summary.Author) || !hostedTriggerTime(z.Summary.CreatedAt) || !hostedTriggerTime(z.Summary.UpdatedAt) || z.Summary.UpdatedAt.Before(z.Summary.CreatedAt) {
		return false
	}
	ack := z.Acknowledgement
	if ack != (IssueComment{}) && (ack.ID <= 0 || z.Summary.ID == ack.ID || !publicationValidActor(ack.Author) || !publicationActor(z.Summary.Author, ack.Author) || !hostedTriggerTime(ack.CreatedAt) || !hostedTriggerTime(ack.UpdatedAt) || ack.UpdatedAt.Before(ack.CreatedAt) || !standingFinishedAck(ack.Body)) {
		return false
	}
	parsed, ok := parseStandingZero(z.Summary.Body)
	return ok && parsed.ProviderRunID == z.ProviderRunID && parsed.HeadSHA == z.HeadSHA && parsed.BaseSHA == z.BaseSHA && parsed.SelectedFiles == z.SelectedFiles && parsed.IgnoredFiles == z.IgnoredFiles && slices.Equal(parsed.Architecture, z.Architecture)
}
