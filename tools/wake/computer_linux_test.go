package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

func TestSampleComputer(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	process := func(pid, parent int, name string, mb int, cgroup string, environ ...string) {
		write(fmt.Sprintf("proc/%d/status", pid), fmt.Sprintf("Name:\t%s\nPPid:\t%d\nRssAnon:\t%d kB\nRssFile:\t999999 kB\nRssShmem:\t0 kB\n", name, parent, mb<<10))
		write(fmt.Sprintf("proc/%d/stat", pid), fmt.Sprintf("%d (%s) S %s", pid, name, strings.Repeat("1 ", 40)))
		write(fmt.Sprintf("proc/%d/environ", pid), strings.Join(environ, "\x00"))
		write(fmt.Sprintf("proc/%d/cgroup", pid), "0::"+cgroup+"\n")
		write(fmt.Sprintf("proc/%d/cmdline", pid), "java\x00-Dpassword=hunter2")
	}
	pressure := "some avg10=1.00 avg60=50.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=%s avg300=0.00 total=1\n"
	write("proc/meminfo", "MemTotal:       10240000 kB\nMemFree:  1 kB\nMemAvailable:    5120000 kB\n")
	write("proc/pressure/memory", fmt.Sprintf(pressure, "12.50"))
	write("proc/2/status", "Name:\tkthreadd\nPPid:\t0\n")
	process(10, 1, "2.1.355", 400, "/user/chats.service")
	process(11, 10, "node", 100, "/user/chats.service")                                                 // found through its parent
	process(12, 1, "java", 3000, "/user/heavy.scope", "TOKEN=hunter2", "CLAUDE_CODE_SESSION_ID=chat-a") // detached
	process(13, 1, "postgres", 300, "/system")
	process(14, 1, "postgres", 300, "/system")
	process(15, 1, "codex", 50, "/user/codex.service")
	process(16, 15, "go", 200, "/user/codex.service", "CODEX_THREAD_ID=thread-b")
	registration, _ := json.Marshal(claudeRegistration{PID: 10, SessionID: "chat-a"})
	write("sessions/10.json", string(registration))
	for group, limits := range map[string][3]string{"user": {"max", "max", "0.00"}, "user/chats.service": {"4294967296", "4831838208", "45.00"}, "user/codex.service": {"max", "max", "0.00"}, "user/heavy.scope": {"1048576", "1048576", "99.00"}} {
		write("cgroup/"+group+"/memory.high", limits[0]+"\n")
		write("cgroup/"+group+"/memory.max", limits[1]+"\n")
		write("cgroup/"+group+"/memory.current", "3221225472\n")
		write("cgroup/"+group+"/memory.pressure", fmt.Sprintf(pressure, limits[2]))
		write("cgroup/"+group+"/memory.events", "low 0\nhigh 7\nmax 2\noom 5\n")
	}
	s := &computerSampler{proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), disk: root, sessions: filepath.Join(root, "sessions"), name: "WSL on desk"}
	got, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	if report := (computers.Report{Host: "desk", Reading: got.reading, Answers: []computers.Answer{}}); !report.Valid() {
		t.Fatalf("invalid report %+v", report)
	}
	raw, _ := json.Marshal(got.reading)
	if strings.Contains(string(raw), "hunter2") {
		t.Fatalf("a secret left the computer: %s", raw)
	}
	r := got.reading
	if r.MemoryTotalMB != 10000 || r.MemoryFreeMB != 5000 || r.StallPercent == nil || *r.StallPercent != 12.5 || r.DiskTotalMB == 0 {
		t.Fatalf("%+v", r)
	}
	want := []computers.User{
		{Program: "java", MemoryMB: 3500, ChatKind: "claude", ChatID: "chat-a"},
		{Program: "postgres", MemoryMB: 600},
		{Program: "go", MemoryMB: 200, ChatKind: "codex", ChatID: "thread-b"},
	}
	if fmt.Sprint(r.Users) != fmt.Sprint(want) {
		t.Fatalf("users %+v, want %+v", r.Users, want)
	}
	// Only a group that holds the chats themselves counts: a single job at its
	// own small limit is meant to be held back.
	if len(r.Groups) != 1 || r.Groups[0] != (computers.Group{Name: "chats.service", MemoryMB: 3072, LimitMB: 4096, StallPercent: 45}) || got.hits["chats.service"] != 9 {
		t.Fatalf("groups %+v %v", r.Groups, got.hits)
	}
	if s.rising() {
		t.Fatal("no stall in the last 10 seconds, but it is called rising")
	}
	write("cgroup/user/chats.service/memory.pressure", "full avg10=6.00 avg60=1.00 avg300=0.00 total=1\n")
	if !s.rising() {
		t.Fatal("a stall that began in the chats' group was missed")
	}
	if err := os.Remove(filepath.Join(root, "proc", "meminfo")); err != nil {
		t.Fatal(err)
	}
	s.taken = s.taken.Add(-computerEvery)
	if _, err := s.read(); err != errNoReading {
		t.Fatal(err)
	}
}

// The real files of this machine must give a valid reading.
func TestSampleThisComputer(t *testing.T) {
	if _, err := os.Stat("/proc/meminfo"); err != nil {
		t.Skip("no /proc")
	}
	got, err := sampleComputer("desk").read()
	if err != nil {
		t.Fatal(err)
	}
	if report := (computers.Report{Host: "desk", Reading: got.reading, Answers: []computers.Answer{}}); !report.Valid() {
		t.Fatalf("invalid report %+v", report)
	}
	t.Logf("%+v", got.reading)
}

func TestRegisteredChatAncestryOverridesInheritedOtherChat(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	process := func(pid, parent, mb int, name, group, env string) {
		t.Helper()
		write(fmt.Sprintf("proc/%d/status", pid), fmt.Sprintf("Name:\t%s\nPPid:\t%d\nRssAnon:\t%d kB\n", name, parent, mb<<10))
		write(fmt.Sprintf("proc/%d/stat", pid), fmt.Sprintf("%d (%s) S %s", pid, name, strings.Repeat("1 ", 40)))
		write(fmt.Sprintf("proc/%d/environ", pid), env)
		write(fmt.Sprintf("proc/%d/cgroup", pid), "0::/"+group+"\n")
	}
	register := func(pid int, id string) {
		t.Helper()
		raw, err := json.Marshal(claudeRegistration{PID: pid, SessionID: id})
		if err != nil {
			t.Fatal(err)
		}
		write(fmt.Sprintf("sessions/%d.json", pid), string(raw))
	}
	inherited := "CODEX_THREAD_ID=thread-b"
	process(9, 1, 80, "codex", "outer", inherited)
	process(10, 9, 100, "2.1.355", "first", inherited)
	register(10, "chat-a")
	process(11, 10, 40, "node", "job", inherited)
	process(12, 11, 20, "java", "job", "")
	process(13, 11, 60, "claude", "nested", inherited)
	register(13, "chat-c")
	process(14, 13, 30, "node", "job", inherited)
	process(15, 1, 10, "detached", "job", inherited)
	for _, name := range []string{"outer", "first", "nested", "job"} {
		write("cgroup/"+name+"/memory.max", "1048576\n")
	}
	s := &computerSampler{proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), sessions: filepath.Join(root, "sessions")}
	got := s.scan()
	want := map[string]computers.User{
		"chat-a":   {Program: "claude", MemoryMB: 160, ChatKind: "claude", ChatID: "chat-a"},
		"chat-c":   {Program: "claude", MemoryMB: 90, ChatKind: "claude", ChatID: "chat-c"},
		"thread-b": {Program: "codex", MemoryMB: 90, ChatKind: "codex", ChatID: "thread-b"},
	}
	if len(got.users) != len(want) {
		t.Fatalf("users %+v, want %+v", got.users, want)
	}
	for _, user := range got.users {
		if expected, ok := want[user.ChatID]; !ok || user != expected {
			t.Fatalf("wrong attribution %+v, want %+v", user, want)
		}
	}
	if len(got.groups) != 3 {
		t.Fatalf("only actual chat root groups should be counted: %v", got.groups)
	}
	for _, name := range []string{"outer", "first", "nested"} {
		if !slices.Contains(got.groups, filepath.Join(root, "cgroup", name)) {
			t.Fatalf("missing root group %q: %v", name, got.groups)
		}
	}
}

func TestStaleClaudeRegistryDoesNotFollowReusedProcessID(t *testing.T) {
	root := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	proc := func(pid int, name, generation, env string) {
		t.Helper()
		write(fmt.Sprintf("proc/%d/status", pid), fmt.Sprintf("Name:\t%s\nPPid:\t1\nRssAnon:\t1024 kB\n", name))
		// /proc stat field 22 is start time; index 19 after the closing name.
		write(fmt.Sprintf("proc/%d/stat", pid), fmt.Sprintf("%d (%s) S %s%s %s", pid, name, strings.Repeat("1 ", 18), generation, strings.Repeat("1 ", 20)))
		write(fmt.Sprintf("proc/%d/environ", pid), env)
		write(fmt.Sprintf("proc/%d/cgroup", pid), "0::/agent\n")
	}
	register := func(id string, updated int64) {
		t.Helper()
		raw, err := json.Marshal(claudeRegistration{PID: 10, SessionID: id, UpdatedAt: updated})
		if err != nil {
			t.Fatal(err)
		}
		write("sessions/10.json", string(raw))
	}
	write("cgroup/agent/memory.max", "1048576\n")
	s := &computerSampler{proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), sessions: filepath.Join(root, "sessions")}
	expectScan := func(got processScan, want computers.User, group bool) {
		t.Helper()
		if len(got.users) != 1 || got.users[0] != want {
			t.Fatalf("wrong process attribution: %+v, want %+v", got.users, want)
		}
		if (len(got.groups) == 1) != group {
			t.Fatalf("wrong chat-specific group membership: %v", got.groups)
		}
	}
	expect := func(want computers.User, group bool) {
		t.Helper()
		expectScan(s.scan(), want, group)
	}
	register("chat-a", 1)
	proc(10, "2.1.355", "100", "")
	expect(computers.User{Program: "claude", MemoryMB: 1, ChatKind: "claude", ChatID: "chat-a"}, true)

	// A registry writer may temporarily expose invalid JSON. Do not attribute
	// from it, but keep the old generation when the same registration returns.
	write("sessions/10.json", "{")
	proc(10, "java", "101", "")
	expect(computers.User{Program: "java", MemoryMB: 1}, false)
	register("chat-a", 1)
	expect(computers.User{Program: "java", MemoryMB: 1}, false)

	// A failed directory listing must likewise not forget the old binding.
	if err := os.Rename(s.sessions, s.sessions+".unavailable"); err != nil {
		t.Fatal(err)
	}
	expect(computers.User{Program: "java", MemoryMB: 1}, false)
	if err := os.Rename(s.sessions+".unavailable", s.sessions); err != nil {
		t.Fatal(err)
	}
	expect(computers.User{Program: "java", MemoryMB: 1}, false)

	// A previously registered PID is reused by another runtime. Its new start
	// time and fresh environment must win over the unchanged registry entry.
	proc(10, "codex", "200", "CODEX_THREAD_ID=thread-b")
	expect(computers.User{Program: "codex", MemoryMB: 1, ChatKind: "codex", ChatID: "thread-b"}, true)
	expect(computers.User{Program: "codex", MemoryMB: 1, ChatKind: "codex", ChatID: "thread-b"}, true)
	// The registry binding survives an absent PID; a later unrelated job does
	// not become a registered chat just because its process number matches.
	if err := os.RemoveAll(filepath.Join(root, "proc", "10")); err != nil {
		t.Fatal(err)
	}
	if got := s.scan(); len(got.users) != 0 {
		t.Fatalf("absent PID was attributed: %v", got.users)
	}
	proc(10, "java", "300", "")
	expect(computers.User{Program: "java", MemoryMB: 1}, false)
	// A genuine updated registration (including a resumed identical session)
	// can bind a new generation again.
	proc(10, "claude", "400", "")
	register("chat-a", 2)
	expect(computers.User{Program: "claude", MemoryMB: 1, ChatKind: "claude", ChatID: "chat-a"}, true)

	// A brand-new sampler sees a legitimate registration, then that process
	// exits and its PID is reused before the first process walk. No old cache
	// is available: the registry snapshot itself must bind the old generation.
	s = &computerSampler{proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), sessions: filepath.Join(root, "sessions")}
	snapshot := s.registeredChats()
	if snapshot[10].started != "400" {
		t.Fatal("registration snapshot did not capture the old generation")
	}
	proc(10, "codex", "500", "CODEX_THREAD_ID=thread-c")
	want := computers.User{Program: "codex", MemoryMB: 1, ChatKind: "codex", ChatID: "thread-c"}
	expectScan(s.scanRegistered(snapshot), want, true)
	expect(want, true)

	// A registration captured with no process must likewise not attach to a
	// newly appearing PID, either in this snapshot or in later scans.
	s = &computerSampler{proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup"), sessions: filepath.Join(root, "sessions")}
	if err := os.RemoveAll(filepath.Join(root, "proc", "10")); err != nil {
		t.Fatal(err)
	}
	snapshot = s.registeredChats()
	proc(10, "java", "600", "")
	want = computers.User{Program: "java", MemoryMB: 1}
	expectScan(s.scanRegistered(snapshot), want, false)
	expect(want, false)

	// A successful complete listing prunes deliberately removed files.
	if err := os.Remove(filepath.Join(s.sessions, "10.json")); err != nil {
		t.Fatal(err)
	}
	expect(want, false)
	if len(s.registrations) != 0 {
		t.Fatal("removed registry file retained an unbounded fence")
	}
}
