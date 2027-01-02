package reviewworkspace

import (
	"bytes"
	"context"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const changedFilesOutputLimit = 8 << 20
const changedFilesCountLimit = 10000

// ChangedFileCoverage records how provider path claims relate to the owned
// comparison. Unavailable means Git/workspace proof could not be completed;
// invalid means the source was verified but the claims were empty, duplicated
// or outside the comparison.
type ChangedFileCoverage uint8

const (
	ChangedFileCoverageUnavailable ChangedFileCoverage = iota
	ChangedFileCoverageInvalid
	ChangedFileCoveragePartial
	ChangedFileCoverageComplete
)

// ChangedFiles returns the complete portable source paths in the admitted
// merge-base-to-candidate comparison. It does not establish review coverage.
func (m *Manager) ChangedFiles(ctx context.Context, w Workspace) ([]string, error) {
	if m == nil || ctx == nil {
		return nil, errInput
	}
	ctx, cancel := context.WithTimeout(ctx, materializationBudget)
	defer cancel()
	if err := m.verify(ctx, w); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	if err := m.run(ctx, w.Directory, &output, changedFilesOutputLimit, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-renames", "--name-only", "-z", w.MergeBaseSHA, w.CandidateSHA, "--"); err != nil {
		return nil, err
	}
	paths, err := parseChangedPaths(output.Bytes())
	if err != nil {
		return nil, err
	}
	if err = m.verify(ctx, w); err != nil {
		return nil, err
	}
	return paths, nil
}

// ReviewFileCount counts a Git-detected rename once for the review budget,
// using Git's standard 50-percent similarity threshold explicitly.
// ChangedFiles remains the complete, independently validated old/new path set;
// neither this count nor rename detection changes the canonical patch anchor.
func (m *Manager) ReviewFileCount(ctx context.Context, w Workspace) (int64, error) {
	if m == nil || ctx == nil {
		return 0, errInput
	}
	ctx, cancel := context.WithTimeout(ctx, materializationBudget)
	defer cancel()
	raw, err := m.ChangedFiles(ctx, w)
	if err != nil {
		return 0, err
	}
	logical, err := m.reviewPaths(ctx, w, raw)
	return int64(len(logical)), err
}

// CoversChangedFiles checks complete raw coverage, allowing only the old side
// of a materialized Git-detected rename to be omitted. Claims cannot introduce
// paths, repeat paths or omit any remaining new, modified or deleted path.
func (m *Manager) CoversChangedFiles(ctx context.Context, w Workspace, claims []string) (bool, error) {
	coverage, err := m.QualifyChangedFileCoverage(ctx, w, claims)
	return coverage == ChangedFileCoverageComplete, err
}

// QualifyChangedFileCoverage distinguishes complete raw/logical comparison
// coverage from a positive proper subset of the verified raw path set.
// Unclaimed, independently proven binary paths do not count against coverage. It
// never accepts duplicate or foreign claims. Source/workspace failures are
// returned as unavailable with an error; invalid claims return invalid without
// an error so callers can retain them as an ordinary failed capture.
func (m *Manager) QualifyChangedFileCoverage(ctx context.Context, w Workspace, claims []string) (ChangedFileCoverage, error) {
	if m == nil || ctx == nil {
		return ChangedFileCoverageUnavailable, errInput
	}
	ctx, cancel := context.WithTimeout(ctx, materializationBudget)
	defer cancel()
	raw, err := m.ChangedFiles(ctx, w)
	if err != nil {
		return ChangedFileCoverageUnavailable, err
	}
	if len(raw) == 0 || len(claims) == 0 || len(claims) > len(raw) {
		return ChangedFileCoverageInvalid, nil
	}
	allowed := make(map[string]struct{}, len(raw))
	for _, path := range raw {
		allowed[path] = struct{}{}
	}
	seen := make(map[string]struct{}, len(claims))
	for _, path := range claims {
		if _, ok := allowed[path]; !ok {
			return ChangedFileCoverageInvalid, nil
		}
		if _, ok := seen[path]; ok {
			return ChangedFileCoverageInvalid, nil
		}
		seen[path] = struct{}{}
	}
	// ChangedFiles has already verified the complete original path set and final
	// workspace. An exact set needs no additional Git collection.
	if len(seen) == len(raw) {
		if err := ctx.Err(); err != nil {
			return ChangedFileCoverageUnavailable, &operationalError{err}
		}
		return ChangedFileCoverageComplete, nil
	}
	renames := make(map[string]string)
	logical, err := m.reviewPathsWithRenames(ctx, w, raw, renames)
	if err != nil {
		return ChangedFileCoverageUnavailable, err
	}
	var missing []string
	for _, path := range logical {
		if _, ok := seen[path]; !ok {
			missing = append(missing, path)
		}
	}
	if len(missing) == 0 {
		return ChangedFileCoverageComplete, nil
	}
	// Review providers skip binary content such as images, so an unclaimed
	// binary path does not make coverage partial only when pinned object
	// content also proves it. Every uncertain or text path must be claimed.
	binary, err := m.binaryPaths(ctx, w, raw, missing, renames)
	if err != nil {
		return ChangedFileCoverageUnavailable, err
	}
	for _, path := range missing {
		if !binary[path] {
			return ChangedFileCoveragePartial, nil
		}
	}
	return ChangedFileCoverageComplete, nil
}

// binaryPaths uses Git's binary report as a necessary filter, not proof:
// the comparison's attributes may influence numstat. Require independent
// content evidence from every present side of an ordinary regular file.
func (m *Manager) binaryPaths(ctx context.Context, w Workspace, raw, missing []string, renames map[string]string) (map[string]bool, error) {
	var output bytes.Buffer
	if err := m.run(ctx, w.Directory, &output, changedFilesOutputLimit, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-renames", "--numstat", "-z", w.MergeBaseSHA, w.CandidateSHA, "--"); err != nil {
		return nil, err
	}
	data := output.Bytes()
	if len(data) != 0 && data[len(data)-1] != 0 || bytes.Count(data, []byte{0}) > changedFilesCountLimit {
		return nil, errVerification
	}
	allowed := make(map[string]bool, len(raw))
	for _, path := range raw {
		allowed[path] = true
	}
	binary := make(map[string]bool)
	if len(data) == 0 {
		return binary, nil
	}
	for _, entry := range bytes.Split(data[:len(data)-1], []byte{0}) {
		fields := bytes.SplitN(entry, []byte{'\t'}, 3)
		if len(fields) != 3 || !allowed[string(fields[2])] {
			return nil, errVerification
		}
		if string(fields[0]) == "-" && string(fields[1]) == "-" {
			binary[string(fields[2])] = true
		}
	}
	if len(binary) != 0 {
		output.Reset()
		if err := m.run(ctx, w.Directory, &output, changedFilesOutputLimit, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-renames", "--diff-filter=T", "--name-only", "-z", w.MergeBaseSHA, w.CandidateSHA, "--"); err != nil {
			return nil, err
		}
		for _, path := range bytes.Split(output.Bytes(), []byte{0}) {
			delete(binary, string(path))
		}
	}
	// Bound the combined optional object reads to the existing output budget.
	// A blob too large to prove, an unavailable read or a nonregular side
	// remains claim-required rather than expanding positive coverage.
	remaining := int64(changedFilesOutputLimit)
	proved := make(map[string]bool)
	for _, path := range missing {
		if err := ctx.Err(); err != nil {
			return nil, &operationalError{err}
		}
		if !binary[path] {
			continue
		}
		oldPresent, oldBinary := m.binaryBlobSide(ctx, w.Directory, w.MergeBaseSHA, path, &remaining)
		newPresent, newBinary := m.binaryBlobSide(ctx, w.Directory, w.CandidateSHA, path, &remaining)
		if (oldPresent || newPresent) && (!oldPresent || oldBinary) && (!newPresent || newBinary) {
			// A rename additionally requires proof of its original pinned path.
			if source, renamed := renames[path]; renamed {
				present, binary := m.binaryBlobSide(ctx, w.Directory, w.MergeBaseSHA, source, &remaining)
				if !present || !binary {
					continue
				}
			}
			proved[path] = true
		}
	}
	if err := m.verify(ctx, w); err != nil {
		return nil, err
	}
	return proved, nil
}

// Absence is proved only by a successful exact tree read. An unknown side
// returns present but unproved, so it cannot supply a binary exemption.
func (m *Manager) binaryBlobSide(ctx context.Context, directory, commit, path string, remaining *int64) (present, binary bool) {
	var tree bytes.Buffer
	if err := m.run(ctx, directory, &tree, 64<<10, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", path); err != nil {
		return true, false
	}
	data := tree.Bytes()
	if len(data) == 0 {
		return false, false
	}
	if data[len(data)-1] != 0 || bytes.Count(data, []byte{0}) != 1 {
		return true, false
	}
	header, name, found := bytes.Cut(data[:len(data)-1], []byte{'\t'})
	fields := strings.Fields(string(header))
	if !found || string(name) != path || len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" || !validSHA(fields[2]) {
		return true, false
	}
	sizeText, err := m.output(ctx, directory, "cat-file", "-s", fields[2])
	if err != nil {
		return true, false
	}
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if err != nil || size <= 0 || size > *remaining {
		return true, false
	}
	*remaining -= size
	var content bytes.Buffer
	if err := m.run(ctx, directory, &content, size, "cat-file", "blob", fields[2]); err != nil || int64(content.Len()) != size {
		return true, false
	}
	return true, binaryContentEvidence(content.Bytes())
}

// Git's content-only binary detection checks the first 8000 bytes for NUL.
// Exact bytes, not the comparison's attributes, establish this evidence.
func binaryContentEvidence(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

// The caller first validates every raw path under this same total deadline.
func (m *Manager) reviewPaths(ctx context.Context, w Workspace, raw []string) ([]string, error) {
	return m.reviewPathsWithRenames(ctx, w, raw, nil)
}

func (m *Manager) reviewPathsWithRenames(ctx context.Context, w Workspace, raw []string, renames map[string]string) ([]string, error) {
	var output bytes.Buffer
	// Raw bytes already include every path and its NUL. Name-status adds
	// two bytes for a one-path status or five bytes for each two-path rename.
	statusAllowance := int64(2*len(raw) + len(raw)/2)
	// Explicitly bound exhaustive rename detection, independent of local Git config.
	if err := m.run(ctx, w.Directory, &output, changedFilesOutputLimit+statusAllowance, "diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--find-renames=50%", "-l1000", "--name-status", "-z", w.MergeBaseSHA, w.CandidateSHA, "--"); err != nil {
		return nil, err
	}
	logical, err := reconcileRenamePathsWithSources(output.Bytes(), raw, renames)
	if err != nil {
		return nil, err
	}
	if err := m.verify(ctx, w); err != nil {
		return nil, err
	}
	return logical, nil
}

// A logical record must account for every independently collected raw path.
// Only the old side of an explicit rename may be absent from the result.
func reconcileRenamePaths(data []byte, raw []string) ([]string, error) {
	return reconcileRenamePathsWithSources(data, raw, nil)
}

func reconcileRenamePathsWithSources(data []byte, raw []string, renames map[string]string) ([]string, error) {
	return reconcileRenamePathsWithinTokenLimit(data, raw, renames, 2*changedFilesCountLimit)
}

func reconcileRenamePathsWithinTokenLimit(data []byte, raw []string, renames map[string]string, tokenLimit int) ([]string, error) {
	logical := make([]string, 0, len(raw))
	if len(data) == 0 {
		if len(raw) != 0 {
			return nil, errVerification
		}
		return logical, nil
	}
	if data[len(data)-1] != 0 || bytes.Count(data, []byte{0}) > tokenLimit {
		return nil, errVerification
	}
	remaining := make(map[string]struct{}, len(raw))
	for _, path := range raw {
		remaining[path] = struct{}{}
	}
	consume := func(path []byte) bool {
		value := string(path)
		if _, ok := remaining[value]; !ok {
			return false
		}
		delete(remaining, value)
		return true
	}
	records := bytes.Split(data[:len(data)-1], []byte{0})
	for len(records) > 0 {
		if len(records) < 2 {
			return nil, errVerification
		}
		status, first := string(records[0]), records[1]
		records = records[2:]
		switch status {
		case "A", "D", "M", "T":
			if !consume(first) {
				return nil, errVerification
			}
			logical = append(logical, string(first))
		default:
			if len(status) != 4 || status[0] != 'R' || len(records) == 0 {
				return nil, errVerification
			}
			for _, digit := range status[1:] {
				if digit < '0' || digit > '9' {
					return nil, errVerification
				}
			}
			score, err := strconv.Atoi(status[1:])
			if err != nil || score < 50 || score > 100 || !consume(first) || !consume(records[0]) {
				return nil, errVerification
			}
			if renames != nil {
				renames[string(records[0])] = string(first)
			}
			logical, records = append(logical, string(records[0])), records[1:]
		}
	}
	if len(remaining) != 0 {
		return nil, errVerification
	}
	sort.Strings(logical)
	return logical, nil
}

func parseChangedPaths(data []byte) ([]string, error) {
	if len(data) != 0 && data[len(data)-1] != 0 || bytes.Count(data, []byte{0}) > changedFilesCountLimit {
		return nil, errVerification
	}
	paths := make([]string, 0)
	if len(data) != 0 {
		seen := make(map[string]bool)
		for _, raw := range bytes.Split(data[:len(data)-1], []byte{0}) {
			path := string(raw)
			if !portableChangedPath(path) {
				return nil, errVerification
			}
			if _, ok := seen[path]; !ok {
				seen[path] = true
				paths = append(paths, path)
			}
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func portableChangedPath(path string) bool {
	if path == "" || !utf8.ValidString(path) || strings.ContainsAny(path, "\\:") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
