package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Record is one session, or one registered subagent worktree (Sub) of a session.
type Record struct {
	ID         string    `json:"id"`
	Agent      string    `json:"agent"`
	Sub        bool      `json:"sub,omitempty"`
	Repo       string    `json:"repo"`
	Worktree   string    `json:"worktree"`
	Intent     string    `json:"intent"`
	Guessed    bool      `json:"guessed,omitempty"` // Intent is a prompt, not something the agent stated
	Stale      bool      `json:"stale,omitempty"`   // Intent is from work marked done, and a prompt came since
	Started    time.Time `json:"started"`
	LastPrompt time.Time `json:"lastPrompt"`
	PID        int       `json:"pid,omitempty"`
	PIDStart   uint64    `json:"pidStart,omitempty"`
	Ended      bool      `json:"ended,omitempty"`
	Done       string    `json:"done,omitempty"` // what the finished work achieved; empty while it is in progress
	Told       string    `json:"told,omitempty"`
	Model      string    `json:"model,omitempty"`
	Transcript string    `json:"transcript,omitempty"`
	Dir        string    `json:"dir,omitempty"` // where the session was started; the agent resumes it from there
}

func (r *Record) seen() time.Time {
	if r.LastPrompt.After(r.Started) {
		return r.LastPrompt
	}
	return r.Started
}

// active is when the session last did anything: its last prompt, or a later write to its transcript.
// The transcript covers work that no prompt started, such as a Codex goal.
func (r *Record) active() time.Time {
	if info, err := os.Stat(r.Transcript); err == nil && info.ModTime().After(r.LastPrompt) {
		return info.ModTime()
	}
	return r.LastPrompt
}

// goal says what the session is doing: the intent its agent stated, else the title
// Claude Code gave the session, else the prompt the intent was guessed from.
func (r *Record) goal() string {
	if r.Intent == "" || r.Guessed {
		if title := sessionTitle(r.Transcript); title != "" {
			return title
		}
	}
	return r.Intent
}

// quoted renders a goal, marking one left from finished work so nobody takes it for the current one.
func quoted(goal string, stale bool) string {
	if stale {
		return fmt.Sprintf("last: %q", goal)
	}
	return fmt.Sprintf("%q", goal)
}

// sessionTitle is the title Claude Code writes into a transcript, or "" when there is none.
// It is written soon after the first prompt, repeated often and never changed, so the first one will do.
// shortcut: only the first 4 MB are searched; raise it if titles go missing after a very long first message.
func sessionTitle(transcript string) string {
	f, err := os.Open(transcript)
	if err != nil {
		return ""
	}
	defer f.Close()
	lines := bufio.NewReader(io.LimitReader(f, 4<<20))
	for {
		line, err := lines.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"ai-title"`)) {
			var entry struct{ Type, AITitle string }
			if json.Unmarshal(line, &entry) == nil && entry.Type == "ai-title" {
				return clean(entry.AITitle)
			}
		}
		if err != nil {
			return ""
		}
	}
}

type Store struct{ dir string }

func openStore() *Store {
	dir := os.Getenv("TOWER_STATE_DIR")
	if dir == "" {
		dir = filepath.Join(configDir("XDG_STATE_HOME", filepath.Join(".local", "state")), "tower")
	}
	return &Store{dir}
}

func hashKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}

func (s *Store) path(r *Record) string {
	sub := ""
	if r.Sub {
		sub = r.Worktree
	}
	return filepath.Join(s.dir, "sessions", hashKey(r.ID, sub)+".json")
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Store) save(r *Record) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path(r), append(data, '\n'))
}

func (s *Store) remove(r *Record) { os.Remove(s.path(r)) }

func (s *Store) load(path string) *Record {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var r Record
	if json.Unmarshal(data, &r) != nil || r.ID == "" || !filepath.IsAbs(r.Repo) || !filepath.IsAbs(r.Worktree) {
		return nil
	}
	return &r
}

func (s *Store) top(id string) *Record {
	return s.load(s.path(&Record{ID: id}))
}

// subs returns the session's registered subagent records.
func (s *Store) subs(id string) []*Record {
	var recs []*Record
	for _, r := range s.all() {
		if r.Sub && r.ID == id {
			recs = append(recs, r)
		}
	}
	return recs
}

// all returns every readable record; unreadable files are ignored.
func (s *Store) all() []*Record {
	files, _ := filepath.Glob(filepath.Join(s.dir, "sessions", "*.json"))
	var recs []*Record
	for _, f := range files {
		if r := s.load(f); r != nil {
			recs = append(recs, r)
		}
	}
	return recs
}

func (s *Store) rememberRepo(repo string) {
	path := filepath.Join(s.dir, "repos", hashKey(repo))
	if _, err := os.Stat(path); err != nil {
		writeAtomic(path, []byte(repo))
	}
}

func (s *Store) forgetRepo(repo string) {
	os.Remove(filepath.Join(s.dir, "repos", hashKey(repo)))
}

func (s *Store) repos() []string {
	files, _ := filepath.Glob(filepath.Join(s.dir, "repos", "*"))
	var repos []string
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil && filepath.IsAbs(string(data)) {
			repos = append(repos, string(data))
		}
	}
	return repos
}

func (s *Store) logf(format string, args ...any) {
	appendLine(filepath.Join(s.dir, "tower.log"), fmt.Appendf(nil, time.Now().Format(time.RFC3339)+" "+format+"\n", args...))
}

// appendLine adds data to the end of a file with a single O_APPEND write, creating it if needed.
func appendLine(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Linux reads /proc; everything else (macOS) asks ps.
var hasProc = runtime.GOOS == "linux"

// psInfo is a process's parent, start time and command line from ps, or zeros when it is gone.
// shortcut: one ps run per lookup; read `ps -ax` once per command if hooks get slow with many sessions.
func psInfo(pid int) (parent int, start uint64, command string) {
	cmd := exec.Command("ps", "-o", "ppid=,stat=,lstart=,command=", "-p", strconv.Itoa(pid))
	// lstart is parsed, so pin its language and time zone.
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) < 8 || strings.HasPrefix(f[1], "Z") {
		return 0, 0, ""
	}
	t, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(f[2:7], " "))
	if err != nil {
		return 0, 0, ""
	}
	parent, _ = strconv.Atoi(f[0])
	return parent, uint64(t.Unix()), strings.Join(f[7:], " ")
}

func procFields(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return nil
	}
	return fields
}

// procStart is the process start time (clock ticks on Linux, Unix seconds elsewhere), or 0 when the process is gone.
// Comparing it guards against the PID being reused by another process.
func procStart(pid int) uint64 {
	if !hasProc {
		_, start, _ := psInfo(pid)
		return start
	}
	fields := procFields(pid)
	if fields == nil {
		return 0
	}
	n, _ := strconv.ParseUint(fields[19], 10, 64)
	return n
}

func procParent(pid int) int {
	if !hasProc {
		parent, _, _ := psInfo(pid)
		return parent
	}
	fields := procFields(pid)
	if fields == nil {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}

func isAgentProc(pid int, agent string) bool {
	if !hasProc {
		// shortcut: the command line is split on spaces, so an agent installed under a path with spaces is missed.
		_, _, command := psInfo(pid)
		for i, arg := range strings.Fields(command) {
			if i < 2 && (filepath.Base(arg) == agent || strings.Contains(arg, "/"+agent+"/")) {
				return true
			}
		}
		return false
	}
	if comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); strings.TrimSpace(string(comm)) == agent {
		return true
	}
	if exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); filepath.Base(exe) == agent || strings.Contains(exe, "/"+agent+"/") {
		return true
	}
	cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	for i, arg := range strings.Split(string(cmdline), "\x00") {
		if i < 2 && filepath.Base(arg) == agent {
			return true
		}
	}
	return false
}

// agentPID finds the agent process this command runs under, or 0 when it cannot.
var agentPID = func(agent string) int {
	if agent == "claude" {
		if n, err := strconv.Atoi(os.Getenv("CLAUDE_PID")); err == nil && procStart(n) != 0 {
			return n
		}
	}
	pid := os.Getppid()
	for range 8 {
		if pid <= 1 {
			break
		}
		if isAgentProc(pid, agent) {
			return pid
		}
		pid = procParent(pid)
	}
	return 0
}

// holdsThread reports whether a process has a file of the Codex thread open. Codex runs every thread
// in one app-server process, which keeps a thread's writer lock and transcript, both named with the
// thread ID, open for as long as the thread is loaded. When the process's files cannot be listed
// the answer is yes, so a session is never dropped on a guess.
// The files are only read about, never locked: probing the lock itself could make Codex fail to take it.
func holdsThread(pid int, id string) bool {
	if !hasProc {
		// shortcut: one lsof run per Codex session; list every process once per command if that gets slow.
		out, err := exec.Command("lsof", "-p", strconv.Itoa(pid), "-Fn").Output()
		return err != nil || strings.Contains(string(out), id)
	}
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	fds, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, fd := range fds {
		if target, _ := os.Readlink(filepath.Join(dir, fd.Name())); strings.Contains(target, id) {
			return true
		}
	}
	return false
}

// held reports whether the record's process exists and still runs this session.
func held(r *Record) bool {
	if r.PID <= 0 || r.PIDStart == 0 || procStart(r.PID) != r.PIDStart {
		return false
	}
	// shortcut: a Codex thread with no transcript (one no hook reported, or an ephemeral one) may keep
	// no files, so it still lives as long as its process; find its files another way if those linger.
	return r.Agent != "codex" || r.Transcript == "" || holdsThread(r.PID, r.ID)
}

const noPIDTimeout = 12 * time.Hour

func alive(r *Record) bool {
	if r.Ended {
		return false
	}
	if r.PID > 0 {
		return held(r)
	}
	// shortcut: no process found for this agent, so fall back to a quiet-period timeout.
	return time.Since(r.seen()) < noPIDTimeout
}

// liveSet marks live records: a session by its process, a subagent by its coordinator.
func liveSet(recs []*Record) map[*Record]bool {
	tops := map[string]bool{}
	for _, r := range recs {
		if !r.Sub && alive(r) {
			tops[r.ID] = true
		}
	}
	live := map[*Record]bool{}
	for _, r := range recs {
		live[r] = tops[r.ID] && !r.Ended
	}
	return live
}
