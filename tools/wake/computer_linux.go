package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

// computerSampler reads the environment this helper runs in: in WSL that is
// WSL, not Windows. All projects share it, so more projects cost no more reads.
type computerSampler struct {
	proc, cgroup, disk, sessions, name string
	pidDomain                          string

	mu     sync.Mutex
	taken  time.Time
	sample computerSample

	scanMu   sync.Mutex
	scanning bool
	scanned  processScan
	known    map[int]processChat
	// Bind each observed registry file to its process generation, even when
	// a subsequent read of that file fails.
	registrations map[string]registeredChat
}

type processScan struct {
	users  []computers.User
	groups []string // cgroup paths the agent chats run in, limited ones only
}

// processChat retains only the attribution and when it was read. Exec
// preserves the process start time but can replace its environment.
type processChat struct {
	started, kind, id string
	// Both are retained only when the inherited environment is ambiguous.
	codexID, claudeID string
	readAt            time.Time
}

// registeredChat tracks only a registry identity and the proc start generation
// first observed with it. An unchanged stale entry must not attach to a reused PID.
type registrationIdentity struct {
	pid                  int
	sessionID            string
	updatedAt            int64
	pidDomain, procStart string
}

type registeredChat struct {
	registrationIdentity
	started string
}

const chatEnvironmentRefresh = time.Minute

var computerSamplers sync.Map

func sampleComputer(host string) computerSource {
	home, _ := os.UserHomeDir()
	name := host
	if release, _ := os.ReadFile("/proc/sys/kernel/osrelease"); bytes.Contains(bytes.ToLower(release), []byte("microsoft")) {
		name = "WSL on " + host
	}
	shared, _ := computerSamplers.LoadOrStore(host, &computerSampler{proc: "/proc", cgroup: "/sys/fs/cgroup", disk: home, sessions: claudeSessionsDir(), name: name, pidDomain: linuxPIDDomain("/etc/machine-id", "/proc/self/ns/pid")})
	return shared.(*computerSampler)
}

func (s *computerSampler) rising() bool {
	s.scanMu.Lock()
	groups := s.scanned.groups
	s.scanMu.Unlock()
	files := []string{filepath.Join(s.proc, "pressure", "memory")}
	for _, group := range groups {
		files = append(files, filepath.Join(group, "memory.pressure"))
	}
	return slices.ContainsFunc(files, func(file string) bool {
		stall, ok := fullStall(file, "avg10=")
		return ok && stall >= risingStall
	})
}

func (s *computerSampler) read() (computerSample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.taken.IsZero() && time.Since(s.taken) < computerEveryTight/2 {
		return s.copy(), nil
	}
	total, free, ok := meminfo(filepath.Join(s.proc, "meminfo"))
	if !ok {
		return computerSample{}, errNoReading
	}
	reading := computers.Reading{Name: s.name, MemoryTotalMB: total, MemoryFreeMB: min(free, total), Groups: []computers.Group{}}
	if stall, ok := fullStall(filepath.Join(s.proc, "pressure", "memory"), "avg60="); ok {
		reading.StallPercent = &stall
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(s.disk, &disk); err != nil {
		return computerSample{}, err
	}
	// As df counts it: space kept for root is neither total nor free.
	reading.DiskFreeMB = int64(disk.Bavail) * int64(disk.Bsize) >> 20
	reading.DiskTotalMB = int64(disk.Blocks-disk.Bfree+disk.Bavail) * int64(disk.Bsize) >> 20
	scan := s.processes()
	reading.Users = scan.users
	hits := map[string]int64{}
	for _, path := range scan.groups {
		if group, count, ok := readGroup(path); ok {
			if _, twice := hits[group.Name]; !twice {
				hits[group.Name] = count
				reading.Groups = append(reading.Groups, group)
			}
		}
	}
	reading.Groups = computers.BoundedGroups(reading.Groups)
	s.sample, s.taken = computerSample{reading: reading, hits: hits, claude: lastClaudeUsage(s.disk, time.Now())}, time.Now()
	return s.copy(), nil
}

// copy keeps one project's reporter from changing another's reading.
func (s *computerSampler) copy() computerSample {
	out := computerSample{reading: s.sample.reading, hits: maps.Clone(s.sample.hits)}
	if s.sample.claude != nil {
		usage := *s.sample.claude
		usage.Windows = slices.Clone(usage.Windows)
		out.claude = &usage
	}
	out.reading.Groups = slices.Clone(out.reading.Groups)
	out.reading.Users = slices.Clone(out.reading.Users)
	if out.reading.StallPercent != nil {
		stall := *out.reading.StallPercent
		out.reading.StallPercent = &stall
	}
	return out
}

// processes returns the last finished look at the processes and starts the
// next one. On a stalled computer that look can hang, and the reading must
// still go out, so it waits only briefly.
func (s *computerSampler) processes() processScan {
	s.scanMu.Lock()
	if !s.scanning {
		s.scanning = true
		done := make(chan struct{})
		go func() {
			found := s.scan()
			s.scanMu.Lock()
			s.scanned, s.scanning = found, false
			s.scanMu.Unlock()
			close(done)
		}()
		s.scanMu.Unlock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		s.scanMu.Lock()
	}
	defer s.scanMu.Unlock()
	out := s.scanned
	if out.users == nil {
		out.users = []computers.User{}
	}
	return out
}

type process struct {
	name   string
	parent int
	kb     int64
	chat   processChat
	// True only for recognized runtime roots, not inherited environment IDs.
	chatRoot bool
}

// claudeVersion is what a Claude Code process calls itself.
var claudeVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func (s *computerSampler) scan() processScan {
	return s.scanRegistered(s.registeredChats())
}

func (s *computerSampler) scanRegistered(registered map[int]registeredChat) processScan {
	entries, _ := os.ReadDir(s.proc)
	all := map[int]process{}
	known := map[int]processChat{}
	limited := map[string]bool{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(s.proc, entry.Name())
		status, err := os.ReadFile(filepath.Join(dir, "status"))
		if err != nil {
			continue
		}
		p, ok := parseStatus(status)
		if !ok {
			continue // a kernel thread, or already gone
		}
		stat, _ := os.ReadFile(filepath.Join(dir, "stat"))
		p.chat = s.known[pid]
		started := startTime(stat)
		if started == "" || p.chat.started != started || p.chat.readAt.IsZero() ||
			time.Since(p.chat.readAt) >= chatEnvironmentRefresh {
			// Do not retain the environment itself, or mark a failed read as
			// a successful observation. Retry failed reads on the next scan.
			p.chat = processChat{started: started}
			if environ, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
				p.chat = chatFromEnviron(environ)
				p.chat.started, p.chat.readAt = started, time.Now()
			}
		}
		registration, claude := registered[pid]
		if claude {
			// Never attach a registry entry to a generation first seen during
			// the process walk, after the registry snapshot was taken.
			claude = started != "" && registration.started == started
			if claude {
				// The process may also exit during our status/environment reads.
				// Discard that mixed observation rather than overriding a new PID.
				current, _ := os.ReadFile(filepath.Join(dir, "stat"))
				if startTime(current) != started {
					continue
				}
			}
		}
		known[pid] = p.chat
		claudeProcess := p.name == "claude" || claudeVersion.MatchString(p.name)
		if claude {
			p.chat.kind, p.chat.id = "claude", registration.sessionID
		} else if claudeProcess && p.chat.claudeID != "" {
			p.chat.kind, p.chat.id = "claude", p.chat.claudeID
		} else if p.name == "codex" && p.chat.codexID != "" {
			p.chat.kind, p.chat.id = "codex", p.chat.codexID
		}
		// A Claude chat may use another configuration directory, so it
		// may be absent from this helper's session registry. Require both
		// the recognized process name and its own session environment.
		// A detached Gradle/Java/etc. child may inherit the ID but is not
		// a chat root and its job-specific memory group does not count.
		claudeRoot := claude || claudeProcess && p.chat.kind == "claude" && p.chat.id != ""
		if claude || claudeProcess {
			p.name = "claude"
		}
		p.chatRoot = claudeRoot || p.name == "codex" && p.chat.kind == "codex" && p.chat.id != ""
		if claudeRoot || p.name == "codex" {
			for _, group := range s.limitedGroups(dir) {
				limited[group] = true
			}
		}
		all[pid] = p
	}
	s.known = known
	return processScan{users: biggestUsers(all), groups: slices.Sorted(maps.Keys(limited))}
}

func (s *computerSampler) registeredChats() map[int]registeredChat {
	chats := map[int]registeredChat{}
	entries, err := os.ReadDir(s.sessions)
	if err != nil {
		// An unavailable or partial directory listing cannot establish that
		// registrations disappeared. Keep fences but attribute no registry chats.
		return chats
	}
	// Track files, not just the newest valid registration of each PID. A
	// malformed or unreadable newer file must not erase an older file's fence.
	observed := make(map[string]registeredChat)
	bindings := make(map[registrationIdentity]registeredChat)
	for _, retained := range s.registrations {
		bindings[retained.registrationIdentity] = retained
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.sessions, name))
		var r claudeRegistration
		if err != nil || json.Unmarshal(data, &r) != nil || r.PID <= 0 || !workerspawn.Token(r.SessionID, 200) {
			if retained, ok := s.registrations[name]; ok {
				// Preserve the generation, but never attribute a process using
				// a registry file whose current identity could not be read.
				observed[name] = retained
			}
			continue
		}
		// A PID alone is not a registry identity: it may already refer to
		// a different process before this helper's first observation.
		// Claude's Linux registry publishes the process start ticks and the
		// machine/PID-namespace domain that gives those ticks and PID meaning.
		// Older or foreign registrations may still have an environment-based
		// attribution, but cannot establish a registered root.
		if s.pidDomain == "" || r.PIDDomain != s.pidDomain || r.ProcStart == "" {
			continue
		}
		identity := registrationIdentity{pid: r.PID, sessionID: r.SessionID, updatedAt: r.UpdatedAt, pidDomain: r.PIDDomain, procStart: r.ProcStart}
		registration, ok := bindings[identity]
		if !ok {
			// Bind now, not after the process walk may observe a reused PID.
			stat, _ := os.ReadFile(filepath.Join(s.proc, strconv.Itoa(r.PID), "stat"))
			registration = registeredChat{registrationIdentity: identity}
			if started := startTime(stat); started == r.ProcStart {
				registration.started = started
			}
			bindings[identity] = registration
		}
		observed[name] = registration
		if registration.started == "" {
			continue
		}
		// Prefer the newest currently readable registration for this PID.
		if previous, ok := chats[r.PID]; !ok || r.UpdatedAt > previous.updatedAt {
			chats[r.PID] = registration
		}
	}
	// A complete listing establishes which paths are absent, so there is
	// no unbounded history of disappeared registrations.
	s.registrations = observed
	return chats
}

// biggestUsers adds up memory per chat, with everything the chat started, and
// per program for the rest.
func biggestUsers(all map[int]process) []computers.User {
	type key struct{ kind, name string }
	type sum struct {
		kb       int64
		programs map[string]int64
	}
	sums := map[key]*sum{}
	for _, p := range all {
		owner, fallback := p, p
		for steps := 0; !owner.chatRoot && steps < 64; steps++ {
			parent, ok := all[owner.parent]
			if !ok {
				break
			}
			owner = parent
			if fallback.chat.id == "" {
				fallback = parent
			}
		}
		k := key{"", p.name}
		if owner.chatRoot {
			// The closest actual runtime root owns its descendants, even when
			// the root uses another inherited environment or its children do.
			k = key{owner.chat.kind, owner.chat.id}
		} else if fallback.chat.id != "" && (p.chat.id != "" || p.chat.codexID == "" ||
			fallback.chat.kind == "codex" && fallback.chat.id == p.chat.codexID ||
			fallback.chat.kind == "claude" && fallback.chat.id == p.chat.claudeID) {
			// Without a visible runtime root, preserve the nearest recognizable
			// environment fallback. A detached ambiguous process remains
			// attributed to its program.
			k = key{fallback.chat.kind, fallback.chat.id}
		}
		if sums[k] == nil {
			sums[k] = &sum{programs: map[string]int64{}}
		}
		sums[k].kb += p.kb
		sums[k].programs[p.name] += p.kb
	}
	users := []computers.User{}
	for k, total := range sums {
		user := computers.User{Program: k.name, MemoryMB: total.kb >> 10}
		if k.kind != "" {
			user.ChatKind, user.ChatID, user.Program = k.kind, k.name, ""
			for name, kb := range total.programs {
				if best := total.programs[user.Program]; user.Program == "" || kb > best || kb == best && name < user.Program {
					user.Program = name
				}
			}
		}
		users = append(users, user)
	}
	slices.SortFunc(users, func(a, b computers.User) int {
		return cmp.Or(cmp.Compare(b.MemoryMB, a.MemoryMB), cmp.Compare(a.Program, b.Program), cmp.Compare(a.ChatID, b.ChatID))
	})
	return users[:min(len(users), 3)]
}

func parseStatus(status []byte) (process, bool) {
	var p process
	resident := false
	for line := range strings.Lines(string(status)) {
		field, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		value = strings.TrimSpace(value)
		number, _ := strconv.ParseInt(strings.TrimSuffix(value, " kB"), 10, 64)
		switch field {
		case "Name":
			p.name = strings.TrimSpace(strings.Map(func(r rune) rune {
				if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
					return '?'
				}
				return r
			}, value))
		case "PPid":
			p.parent = int(number)
		case "RssAnon", "RssShmem":
			// File pages can be dropped, so they are not what fills memory.
			p.kb += number
			resident = true
		}
	}
	return p, resident && p.name != "" && len(p.name) <= 64
}

// startTime is the process's start, which tells a reused process ID apart.
func startTime(stat []byte) string {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}

// chatFromEnviron picks out only the valid chat IDs. Nothing else in a process's
// environment may leave this function, because it can hold secrets.
func chatFromEnviron(environ []byte) processChat {
	var codex, claude string
	for entry := range bytes.SplitSeq(environ, []byte{0}) {
		if id, ok := bytes.CutPrefix(entry, []byte("CODEX_THREAD_ID=")); ok {
			codex = string(id)
		} else if id, ok := bytes.CutPrefix(entry, []byte("CLAUDE_CODE_SESSION_ID=")); ok {
			claude = string(id)
		}
	}
	switch {
	case workerspawn.Token(codex, 200) && workerspawn.Token(claude, 200):
		return processChat{codexID: codex, claudeID: claude}
	case workerspawn.Token(codex, 200):
		return processChat{kind: "codex", id: codex}
	case workerspawn.Token(claude, 200):
		return processChat{kind: "claude", id: claude}
	}
	return processChat{}
}

// limitedGroups lists the process's memory groups that have their own limit.
func (s *computerSampler) limitedGroups(dir string) []string {
	data, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
	var path string
	found := false
	for line := range strings.Lines(string(data)) {
		relative, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "0::/")
		if !ok {
			continue
		}
		if found || relative != "" && (filepath.IsAbs(relative) || filepath.Clean(relative) != relative ||
			relative == "." || relative == ".." || strings.HasPrefix(relative, "../")) {
			return nil
		}
		path, found = relative, true
	}
	if !found {
		return nil
	}
	var groups []string
	for {
		full := filepath.Join(s.cgroup, path)
		if groupLimit(full) > 0 {
			groups = append(groups, full)
		}
		// The namespace's visible mount root may itself have a limit.
		// Sample it once, then stop before the walk can leave the mount.
		if path == "" || path == "." {
			break
		}
		path = filepath.Dir(path)
	}
	return groups
}

func groupLimit(path string) int64 {
	limit := int64(0)
	for _, file := range []string{"memory.high", "memory.max"} {
		if value, ok := readNumber(filepath.Join(path, file)); ok && value > 0 && (limit == 0 || value < limit) {
			limit = value
		}
	}
	return limit
}

func readGroup(path string) (computers.Group, int64, bool) {
	limit := groupLimit(path) >> 20
	current, ok := readNumber(filepath.Join(path, "memory.current"))
	stall, measured := fullStall(filepath.Join(path, "memory.pressure"), "avg60=")
	if limit <= 0 || !ok || !measured {
		return computers.Group{}, 0, false
	}
	hits := int64(0)
	events, _ := os.ReadFile(filepath.Join(path, "memory.events"))
	for line := range strings.Lines(string(events)) {
		fields := strings.Fields(line)
		if len(fields) == 2 && (fields[0] == "high" || fields[0] == "max") {
			count, _ := strconv.ParseInt(fields[1], 10, 64)
			hits += count
		}
	}
	return computers.Group{Name: groupName(path), MemoryMB: current >> 20, LimitMB: limit, StallPercent: stall}, hits, true
}

// groupName keeps the existing human-readable leaf when possible, and adds
// a stable full-path digest so groups sharing a leaf do not share counters.
// No parent path components are disclosed in the report.
func groupName(path string) string {
	path = filepath.Clean(path)
	sum := sha256.Sum256([]byte(path))
	var leaf strings.Builder
	for _, r := range filepath.Base(path) {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
			r = '?'
		}
		if leaf.Len()+len(string(r)) > 63 {
			break
		}
		leaf.WriteRune(r)
	}
	name := strings.TrimSpace(leaf.String())
	if name == "" {
		name = "cgroup"
	}
	return name + "-" + hex.EncodeToString(sum[:])
}

// readNumber reads one number; "max", which means no limit, is not one.
func readNumber(path string) (int64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	value, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return value, err == nil
}

func meminfo(path string) (total, free int64, ok bool) {
	data, _ := os.ReadFile(path)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, _ := strconv.ParseInt(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			total = kb >> 10
		case "MemAvailable:":
			free, ok = kb>>10, true
		}
	}
	return total, free, ok && total > 0
}

// fullStall is the share of the given period, avg10= or avg60=, in which every task that wanted to
// run was waiting for memory. Older kernels don't measure it.
func fullStall(path, period string) (float64, bool) {
	data, _ := os.ReadFile(path)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "full" {
			continue
		}
		for _, field := range fields[1:] {
			if value, ok := strings.CutPrefix(field, period); ok {
				stall, err := strconv.ParseFloat(value, 64)
				return stall, err == nil && stall >= 0 && stall <= 100
			}
		}
	}
	return 0, false
}

// linuxPIDDomain mirrors the producer's local Linux PID domain. Keep it
// entirely local: it is a namespace fence, not report or chat metadata.
func linuxPIDDomain(machineIDFile, pidNamespacePath string) string {
	machineID, err := os.ReadFile(machineIDFile)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(machineID))
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return ""
	}
	namespace, err := os.Readlink(pidNamespacePath)
	if err != nil || !strings.HasPrefix(namespace, "pid:[") || !strings.HasSuffix(namespace, "]") {
		return ""
	}
	return "linux:" + id + ":" + namespace
}

// A reused PID can still pass signal zero. Only treat a registration as
// stale when we can compare its process start in the same PID domain.
func replacedClaudeProcess(r claudeRegistration) bool {
	if r.ProcStart == "" || r.PIDDomain == "" || r.PIDDomain != linuxPIDDomain("/etc/machine-id", "/proc/self/ns/pid") {
		return false
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(r.PID), "stat"))
	if err != nil {
		return false
	}
	started := startTime(stat)
	return started != "" && started != r.ProcStart
}
