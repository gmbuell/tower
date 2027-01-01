package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

var ctx = context.Background()

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setup makes a repo with a.txt and b.txt committed and two worktrees, wt1 and wt2.
func setup(t *testing.T) (st *Store, root, wt1, wt2 string) {
	t.Helper()
	for key, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
		"CLAUDE_CODE_SESSION_ID": "", "CODEX_THREAD_ID": "",
	} {
		t.Setenv(key, value)
	}
	agentPID = func(string) int { return os.Getpid() }
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The real list of machines must not be read here, or the tests would ask them.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	root, wt1, wt2 = filepath.Join(base, "repo"), filepath.Join(base, "wt1"), filepath.Join(base, "wt2")
	os.Mkdir(root, 0o755)
	run(t, root, "git", "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "a.txt"), "a\n")
	write(t, filepath.Join(root, "b.txt"), "b\n")
	run(t, root, "git", "add", ".")
	run(t, root, "git", "commit", "-q", "-m", "init")
	run(t, root, "git", "worktree", "add", "-q", wt1, "-b", "one")
	run(t, root, "git", "worktree", "add", "-q", wt2, "-b", "two")
	return &Store{filepath.Join(base, "state")}, root, wt1, wt2
}

func hook(st *Store, event, id, cwd, prompt string) string {
	input, _ := json.Marshal(map[string]string{"hook_event_name": event, "session_id": id, "cwd": cwd, "prompt": prompt})
	var out bytes.Buffer
	runHook(st, "claude", bytes.NewReader(input), &out)
	return out.String()
}

func state(t *testing.T, st *Store, root string) *RepoState {
	t.Helper()
	rs, err := loadRepo(ctx, st, filepath.Join(root, ".git"), st.all())
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func TestOverlapBetweenWorktrees(t *testing.T) {
	st, root, wt1, wt2 := setup(t)
	write(t, filepath.Join(wt1, "a.txt"), "one\n")
	run(t, wt1, "git", "commit", "-q", "-am", "committed change")
	write(t, filepath.Join(wt1, "new.txt"), "one\n")
	write(t, filepath.Join(wt2, "a.txt"), "two\n")
	write(t, filepath.Join(wt2, "new.txt"), "two\n")
	write(t, filepath.Join(wt2, "only.txt"), "two\n")
	ovs, _ := state(t, st, root).overlapsFor("", wt1)
	if len(ovs) != 1 || ovs[0].Other.Path != wt2 || strings.Join(ovs[0].Files, ",") != "a.txt,new.txt" {
		t.Fatalf("want wt2 overlapping on a.txt and new.txt, got %+v", ovs)
	}
	if ovs, _ := state(t, st, root).overlapsFor("", root); len(ovs) != 0 {
		t.Fatalf("clean main checkout should not overlap, got %+v", ovs)
	}
}

func TestSymlinkedPathIsSameRepo(t *testing.T) {
	_, root, _, _ := setup(t)
	link := root + "-link"
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	repo, wt, err := where(ctx, link)
	if err != nil || repo != filepath.Join(root, ".git") || wt != root {
		t.Fatalf("got %q %q %v", repo, wt, err)
	}
}

func TestDeadSessions(t *testing.T) {
	st, root, wt1, wt2 := setup(t)
	gone := exec.Command("true")
	gone.Run()
	dead := gone.Process.Pid
	repo := filepath.Join(root, ".git")
	write(t, filepath.Join(wt2, "a.txt"), "two\n")
	st.save(&Record{ID: "clean", Agent: "claude", Repo: repo, Worktree: wt1, Intent: "nothing left", PID: dead, PIDStart: 1})
	st.save(&Record{ID: "dirty", Agent: "claude", Repo: repo, Worktree: wt2, Intent: "half done", PID: dead, PIDStart: 1})
	rs := state(t, st, root)
	if st.top("clean") != nil {
		t.Fatal("dead session in a clean worktree should be dropped")
	}
	if st.top("dirty") == nil || rs.label(wt2) != `idle, last: "half done"` {
		t.Fatalf("dead session with unmerged changes should stay as idle, got %q", rs.label(wt2))
	}
}

func TestSubagentFamilyAndWarnings(t *testing.T) {
	st, root, wt1, wt2 := setup(t)
	if out := hook(st, "SessionStart", "S", root, ""); !strings.Contains(out, "tower intent") {
		t.Fatalf("session start should name the commands, got %q", out)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "S")
	var out bytes.Buffer
	if err := cmdIntent(st, &out, wt1, "build the parser"); err != nil || !strings.Contains(out.String(), "registered") {
		t.Fatalf("subagent registration failed: %v %q", err, out.String())
	}
	write(t, filepath.Join(root, "a.txt"), "coordinator\n")
	write(t, filepath.Join(wt1, "a.txt"), "subagent\n")
	write(t, filepath.Join(wt1, "b.txt"), "subagent\n")
	if out := hook(st, "UserPromptSubmit", "S", root, "<task-notification>\nrefactor the lexer\nmore detail"); strings.Contains(out, "overlaps") {
		t.Fatalf("no warning expected inside a family, got %q", out)
	}
	if got := st.top("S").Intent; got != "refactor the lexer" {
		t.Fatalf("intent should come from the first prompt line, got %q", got)
	}
	write(t, filepath.Join(wt2, "b.txt"), "outsider\n")
	out1 := hook(st, "UserPromptSubmit", "S", root, "next")
	if !strings.Contains(out1, "wt2") || !strings.Contains(out1, "b.txt") || !strings.Contains(out1, "subagent worktree") {
		t.Fatalf("coordinator should hear about its subagent's overlap with an outsider, got %q", out1)
	}
	if out := hook(st, "UserPromptSubmit", "S", root, "again"); strings.Contains(out, "overlaps") {
		t.Fatalf("unchanged overlaps should not warn twice, got %q", out)
	}
	hook(st, "SessionStart", "U", wt2, "")
	if out := hook(st, "UserPromptSubmit", "S", root, "and again"); strings.Contains(out, "overlaps") {
		t.Fatalf("a new label on the same overlap should not warn again, got %q", out)
	}
	if out := hook(st, "SessionStart", "T", root, ""); !strings.Contains(out, "same working tree") {
		t.Fatalf("a second session in the same tree should be told, got %q", out)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "T")
	agentPID = func(string) int { return 0 }
	if err := cmdIntent(st, &out, root, "second session"); err != nil || st.top("T").PID != os.Getpid() {
		t.Fatalf("setting an intent must keep the recorded process: %v %+v", err, st.top("T"))
	}
	hook(st, "SessionEnd", "S", root, "")
	rs := state(t, st, root)
	if len(rs.liveIn(wt1)) != 0 || rs.label(wt1) != `idle, last: "build the parser"` {
		t.Fatalf("subagent should end with its coordinator and keep its intent, got %q", rs.label(wt1))
	}
	// Files are monthly and Glob sorts, so a run across a month boundary still reads in order.
	files, _ := filepath.Glob(filepath.Join(st.dir, "events", "*.jsonl"))
	var data []byte
	for _, f := range files {
		b, _ := os.ReadFile(f)
		data = append(data, b...)
	}
	kinds := ""
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("bad event line %q: %v", line, err)
		}
		kinds += e.Kind + " "
		if e.Kind == "end" && e.Sub && e.Worktree != wt1 {
			t.Fatalf("subagent end event for the wrong worktree: %s", line)
		}
		if e.Kind == "intent" && e.Reason == "command" && (e.Branch == "" || e.Head == "" || e.Changed == nil) {
			t.Fatalf("intent event lacks git state: %s", line)
		}
		if e.Kind == "warn" && (len(e.Overlaps) != 1 || e.Overlaps[0].Other != wt2 || e.Overlaps[0].Files[0] != "b.txt") {
			t.Fatalf("warn event lacks the overlap: %s", line)
		}
	}
	if kinds != "start intent intent warn start start intent end end " {
		t.Fatalf("unexpected event sequence: %s", kinds)
	}
	var board bytes.Buffer
	if err := cmdBoard(st, &board, false, false); err != nil || !strings.Contains(board.String(), "build the parser") {
		t.Fatalf("board: %v\n%s", err, board.String())
	}
}

func TestHookNeverFails(t *testing.T) {
	st, _, _, _ := setup(t)
	var out bytes.Buffer
	runHook(st, "claude", strings.NewReader("not json"), &out)
	runHook(st, "claude", strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"x","cwd":"/nonexistent"}`), &out)
	if out.Len() != 0 {
		t.Fatalf("expected silence, got %q", out.String())
	}
}

func TestInstallPreservesOtherHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, `{"model":"x","hooks":{"SessionStart":[{"matcher":"^startup$","hooks":[{"type":"command","command":"bash herdr.sh session","timeout":10}]}]}}`)
	for range 2 {
		if _, err := editHooks(path, "claude", "/bin/tower", true); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(path)
	text := string(data)
	if strings.Count(text, "/bin/tower hook claude") != len(hookEvents) || !strings.Contains(text, "herdr.sh") || !strings.Contains(text, `"model"`) {
		t.Fatalf("install result wrong:\n%s", text)
	}
	if changed, _ := editHooks(path, "claude", "/bin/tower", true); changed {
		t.Fatal("a repeated install should change nothing")
	}
	if _, err := editHooks(path, "claude", "/bin/tower", false); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	text = string(data)
	if strings.Contains(text, "tower") || !strings.Contains(text, "herdr.sh") || !strings.Contains(text, "^startup$") {
		t.Fatalf("uninstall result wrong:\n%s", text)
	}
}

// The ps path is what macOS uses; ps takes the same flags on Linux, so it is checked here.
func TestPsInfo(t *testing.T) {
	parent, start, command := psInfo(os.Getpid())
	if parent != os.Getppid() || start == 0 || command == "" {
		t.Fatalf("psInfo(self) = %d, %d, %q", parent, start, command)
	}
	if _, again, _ := psInfo(os.Getpid()); again != start {
		t.Fatalf("start time is not stable: %d then %d", start, again)
	}
	if _, start, _ := psInfo(1 << 30); start != 0 {
		t.Fatalf("missing process has start %d", start)
	}
	defer func(old bool) { hasProc = old }(hasProc)
	hasProc = false
	if procStart(os.Getpid()) != start || procParent(os.Getpid()) != parent {
		t.Fatal("procStart and procParent do not use ps")
	}
	if !isAgentProc(os.Getpid(), filepath.Base(os.Args[0])) || isAgentProc(os.Getpid(), "claude") {
		t.Fatalf("isAgentProc misreads %q", command)
	}
}

// begin starts session id in cwd, makes it the caller's session and sets its intent by command.
// It returns what the session was told at its start.
func begin(t *testing.T, st *Store, id, cwd, intent string) string {
	t.Helper()
	told := hook(st, "SessionStart", id, cwd, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	if err := cmdIntent(st, io.Discard, cwd, intent); err != nil {
		t.Fatal(err)
	}
	return told
}

func done(t *testing.T, st *Store, cwd, note string) {
	t.Helper()
	if err := cmdDone(st, io.Discard, cwd, note, ""); err != nil {
		t.Fatal(err)
	}
}

func boardText(t *testing.T, st *Store) string {
	t.Helper()
	var b bytes.Buffer
	if err := cmdBoard(st, &b, false, false); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestDoneHidesFinishedWork(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	write(t, filepath.Join(root, "a.txt"), "fixed\n")
	if b := boardText(t, st); !strings.Contains(b, "fix the parser bug") {
		t.Fatalf("work in progress should be on the board:\n%s", b)
	}
	done(t, st, root, "Fixed the parser")
	if b := boardText(t, st); !strings.Contains(b, "nothing in flight") {
		t.Fatalf("finished work should be off the board, even with uncommitted changes:\n%s", b)
	}
	hook(st, "SessionEnd", "S", root, "")
	if b := boardText(t, st); !strings.Contains(b, "nothing in flight") {
		t.Fatalf("finished work should stay off the board after its session ends:\n%s", b)
	}
}

func TestDoneLeavesOtherSessionsOnBoard(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	begin(t, st, "T", root, "write the docs")
	done(t, st, root, "Docs written")
	if b := boardText(t, st); !strings.Contains(b, "fix the parser bug") || strings.Contains(b, "write the docs") {
		t.Fatalf("only the unfinished session should be on the board:\n%s", b)
	}
}

func TestNewWorkAfterDoneShowsAgain(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	done(t, st, root, "Fixed the parser")
	hook(st, "UserPromptSubmit", "S", root, "yes")
	if b := boardText(t, st); !strings.Contains(b, `last: "fix the parser bug"`) || strings.Contains(b, "yes") {
		t.Fatalf("a prompt after done should reopen the session under its old intent, marked as such:\n%s", b)
	}
	done(t, st, root, "Tests added")
	if err := cmdIntent(st, io.Discard, root, "tune the lexer"); err != nil {
		t.Fatal(err)
	}
	if r := st.top("S"); r.Done != "" {
		t.Fatalf("a new intent should reopen the session, got %+v", r)
	}
	if b := boardText(t, st); !strings.Contains(b, `"tune the lexer"`) || strings.Contains(b, "last:") {
		t.Fatalf("new work should be back on the board:\n%s", b)
	}
}

func TestTitleStandsInForAnUnstatedIntent(t *testing.T) {
	st, root, _, _ := setup(t)
	transcript := filepath.Join(t.TempDir(), "S.jsonl")
	prompt := func(text string) {
		input, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": "S",
			"cwd": root, "prompt": text, "transcript_path": transcript})
		runHook(st, "claude", bytes.NewReader(input), io.Discard)
	}
	shows := func(want string) {
		t.Helper()
		if b := boardText(t, st); !strings.Contains(b, "claude  "+want) {
			t.Fatalf("the board should show %s:\n%s", want, b)
		}
	}
	prompt("why is it slow?")
	shows(`"why is it slow?"`)
	// A message that quotes a title entry is not one.
	quoted := `{"type":"user","message":{"content":"{\"type\":\"ai-title\"}"},"aiTitle":"wrong"}` + "\n"
	write(t, transcript, quoted)
	shows(`"why is it slow?"`)
	write(t, transcript, quoted+"not json \"ai-title\"\n"+`{"type":"ai-title","aiTitle":"Parser speed"}`+"\n")
	shows(`"Parser speed"`)
	if told := hook(st, "SessionStart", "T", root, ""); !strings.Contains(told, "Parser speed") {
		t.Fatalf("other sessions should see the title too, got %q", told)
	}
	hook(st, "SessionEnd", "T", root, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "S")
	if err := cmdIntent(st, io.Discard, root, "make the parser fast"); err != nil {
		t.Fatal(err)
	}
	shows(`"make the parser fast"`)
	done(t, st, root, "Made it fast")
	prompt("yes")
	shows(`last: "make the parser fast"`)
}

func TestPromptAsksForAMissingIntent(t *testing.T) {
	st, root, _, wt2 := setup(t)
	asks := func(prompt string) bool {
		return strings.Contains(hook(st, "UserPromptSubmit", "S", root, prompt), "tower intent")
	}
	hook(st, "SessionStart", "S", root, "")
	if !asks("fix the parser") || !asks("go on") {
		t.Fatal("each prompt should ask for an intent until the agent states one")
	}
	begin(t, st, "S", root, "fix the parser bug")
	if asks("go on") {
		t.Fatal("a stated intent should end the reminders")
	}
	done(t, st, root, "Fixed the parser")
	// The reminder and an overlap warning can fall on the same prompt.
	write(t, filepath.Join(root, "a.txt"), "one\n")
	write(t, filepath.Join(wt2, "a.txt"), "two\n")
	if out := hook(st, "UserPromptSubmit", "S", root, "yes"); !strings.Contains(out, "tower intent") || !strings.Contains(out, "overlaps") {
		t.Fatalf("want the reminder and the warning, got %q", out)
	}
	if !asks("push it") {
		t.Fatal("an intent left from finished work should be asked about until it is replaced")
	}
}

func TestHelpDoesNothingElse(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	// Were --help ignored, install would write to these.
	config := t.TempDir()
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		t.Setenv(key, config)
	}
	t.Setenv("TOWER_STATE_DIR", st.dir)
	t.Chdir(root)
	args, stdout := os.Args, os.Stdout
	defer func() { os.Args, os.Stdout = args, stdout }()
	for _, line := range []string{"--help", "-h", "board --help", "check -h", "intent --help", "intent -h",
		"done --help", "done Fixed --next --help", "log --help", "install --help", "uninstall -h"} {
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		os.Args, os.Stdout = append([]string{"tower"}, strings.Fields(line)...), out
		main()
		out.Close()
		if text, _ := os.ReadFile(out.Name()); string(text) != usage {
			t.Errorf("tower %s should print only the usage text, got %q", line, text)
		}
	}
	if r := st.top("S"); r.Intent != "fix the parser bug" || r.Done != "" {
		t.Errorf("asking for help changed the session: %+v", r)
	}
	if files, _ := os.ReadDir(config); len(files) > 0 {
		t.Errorf("asking for help installed hooks: %v", files)
	}
	if err := cmdIntent(st, io.Discard, root, "--text fix it"); err == nil {
		t.Error("an unknown flag should not become the intent")
	}
	if err := cmdDone(st, io.Discard, root, "--note fixed it", ""); err == nil {
		t.Error("an unknown flag should not become the note")
	}
}

func TestLogListsFinishedWork(t *testing.T) {
	st, root, wt1, wt2 := setup(t)
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil || !strings.Contains(log.String(), "nothing finished yet") {
		t.Fatalf("empty log: %v %q", err, log.String())
	}
	if told := begin(t, st, "S", root, "fix the parser bug"); !strings.Contains(told, "tower done") {
		t.Fatalf("session start should name tower done, got %q", told)
	}
	if err := cmdIntent(st, io.Discard, wt1, "build the lexer"); err != nil {
		t.Fatal(err)
	}
	done(t, st, root, "Fixed the parser; PR https://example.com/pull/41")
	done(t, st, wt1, "Lexer built on branch one")
	if err := cmdDone(st, io.Discard, wt2, "nothing here", ""); err == nil {
		t.Fatal("done in a worktree where the session has no record should fail")
	}
	log.Reset()
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, want := range []string{
		"repo [main]  claude\n", "goal  fix the parser bug\n", "done  Fixed the parser; PR https://example.com/pull/41\n",
		"repo [one]  claude subagent\n", "goal  build the lexer\n", "done  Lexer built on branch one\n",
	} {
		i := strings.Index(log.String()[at:], want)
		if i < 0 {
			t.Fatalf("log should list finished work oldest first; %q is missing or out of order:\n%s", want, log.String())
		}
		at += i + len(want)
	}
	if strings.Contains(log.String(), "nothing here") {
		t.Fatalf("a refused note should not be logged:\n%s", log.String())
	}
}

func TestLogGivesResumeCommand(t *testing.T) {
	st, root, wt1, _ := setup(t)
	dir := filepath.Join(root, "it's here")
	os.Mkdir(dir, 0o755)
	begin(t, st, "S", dir, "fix the parser bug")
	// The agent keeps a session under the directory it started in, wherever later prompts come from.
	hook(st, "UserPromptSubmit", "S", root, "carry on")
	if err := cmdIntent(st, io.Discard, wt1, "build the lexer"); err != nil {
		t.Fatal(err)
	}
	done(t, st, root, "Fixed the parser")
	done(t, st, wt1, "Lexer built")
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	want := "  resume  cd '" + root + `/it'\''s here' && claude --resume S` + "\n"
	if strings.Count(log.String(), want) != 2 {
		t.Fatalf("the session's note and its subagent's should each be followed by %q:\n%s", want, log.String())
	}
}

func TestLogResumesCodexWithItsOwnCommand(t *testing.T) {
	st, root, _, _ := setup(t)
	runHook(st, "codex", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"T","cwd":"`+root+`"}`), io.Discard)
	t.Setenv("CODEX_THREAD_ID", "T")
	done(t, st, root, "Docs written")
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	if want := "  resume  cd " + root + " && codex resume T\n"; !strings.Contains(log.String(), want) {
		t.Fatalf("log should have %q:\n%s", want, log.String())
	}
}

func TestTextLimits(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, strings.Repeat("x", 200))
	done(t, st, root, strings.Repeat("y", 300))
	r := st.top("S")
	if i, d := utf8.RuneCountInString(r.Intent), utf8.RuneCountInString(r.Done); i != 140 || d != 280 {
		t.Fatalf("want an intent of 140 characters and a note of 280, got %d and %d", i, d)
	}
}

func TestLogShowsOnlyGoalsTheAgentStated(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	done(t, st, root, "Fixed the parser")
	// Two prompts arrive before the next done; the first one is not what the work answers.
	hook(st, "UserPromptSubmit", "S", root, "why is the board stale?")
	hook(st, "UserPromptSubmit", "S", root, "push to main")
	done(t, st, root, "Pushed main")
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	text := log.String()
	if !strings.Contains(text, "goal  fix the parser bug\n  done  Fixed the parser\n") {
		t.Fatalf("a goal the agent stated should be shown with its note:\n%s", text)
	}
	if strings.Count(text, "goal  ") != 1 || strings.Contains(text, "why is the board stale?") || !strings.Contains(text, "done  Pushed main\n") {
		t.Fatalf("a note should not be paired with a goal guessed from a prompt:\n%s", text)
	}
}

func TestLogListsEveryStatedGoalBeforeANote(t *testing.T) {
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "review the parser")
	for _, goal := range []string{"fix the parser bug", "fix the parser bug", "add parser tests"} {
		if err := cmdIntent(st, io.Discard, root, goal); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmdDone(st, io.Discard, root, "Tests added", "Review the pull request"); err != nil {
		t.Fatal(err)
	}
	if err := cmdIntent(st, io.Discard, root, "tune the lexer"); err != nil {
		t.Fatal(err)
	}
	done(t, st, root, "Lexer tuned")
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	text := log.String()
	first := "  goal  review the parser\n  goal  fix the parser bug\n  goal  add parser tests\n  done  Tests added\n  next  Review the pull request\n"
	second := "  goal  tune the lexer\n  done  Lexer tuned\n"
	if !strings.Contains(text, first+"  resume  ") || !strings.HasSuffix(text, second+"  resume  cd "+root+" && claude --resume S\n") || strings.Count(text, "goal  ") != 4 || strings.Count(text, "next  ") != 1 {
		t.Fatalf("each note should follow the goals stated since the previous note, repeats dropped, with its next step:\n%s", text)
	}
}

func TestDoneNext(t *testing.T) {
	for _, c := range []struct{ args, note, next string }{
		{"Fixed it", "Fixed it", ""},
		{"Fixed it --next write tests", "Fixed it", "write tests"},
		{"Fixed it --next=write tests", "Fixed it", "write tests"},
	} {
		if note, next := splitNext(strings.Fields(c.args)); note != c.note || next != c.next {
			t.Fatalf("splitNext(%q) = %q, %q", c.args, note, next)
		}
	}
	st, root, _, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	if err := cmdDone(st, io.Discard, root, "Fixed", strings.Repeat("z", 200)); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil || !strings.Contains(log.String(), "  next  "+strings.Repeat("z", 139)+"…\n") {
		t.Fatalf("the next step should be cut at 140 characters: %v\n%s", err, log.String())
	}
}

// codexStart starts Codex thread id in cwd. Codex keeps a loaded thread's transcript open,
// and the test process stands in for Codex, so the returned file is what marks the thread as loaded.
func codexStart(t *testing.T, st *Store, id, cwd string) *os.File {
	t.Helper()
	transcript, err := os.Create(filepath.Join(t.TempDir(), "rollout-"+id+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { transcript.Close() })
	input, _ := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "session_id": id,
		"cwd": cwd, "transcript_path": transcript.Name()})
	runHook(st, "codex", bytes.NewReader(input), io.Discard)
	return transcript
}

// Codex runs every thread in one long-lived process, so that process outliving a thread must not keep it live.
func TestCodexThreadsShareOneProcess(t *testing.T) {
	st, root, wt1, wt2 := setup(t)
	codexStart(t, st, "0199-open", root)
	codexStart(t, st, "0199-shut", wt1).Close()
	// A thread that keeps no transcript has no files to let go of, so only its process can say.
	runHook(st, "codex", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"0199-bare","cwd":"`+wt2+`"}`), io.Discard)
	if st.top("0199-open").PID != os.Getpid() || st.top("0199-shut").PID != os.Getpid() {
		t.Fatal("both threads should be recorded under the one process")
	}
	// Another Codex process loads the closed thread: the record follows it there.
	agentPID = func(string) int { return os.Getppid() }
	codexStart(t, st, "0199-open", root)
	runHook(st, "codex", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"0199-shut","cwd":"`+wt1+`"}`), io.Discard)
	if st.top("0199-open").PID != os.Getpid() || st.top("0199-shut").PID != os.Getppid() {
		t.Fatalf("only a thread its process let go of should move: %+v %+v", st.top("0199-open"), st.top("0199-shut"))
	}
	rs := state(t, st, root)
	if len(rs.liveIn(root)) != 1 || len(rs.liveIn(wt1)) != 0 || len(rs.liveIn(wt2)) != 1 {
		t.Fatalf("want the closed thread dead and the others live, got %d in root, %d in wt1, %d in wt2",
			len(rs.liveIn(root)), len(rs.liveIn(wt1)), len(rs.liveIn(wt2)))
	}
}

// Work that no prompt started, such as a Codex goal, still counts as activity.
func TestBoardShowsWorkNoPromptStarted(t *testing.T) {
	st, root, _, _ := setup(t)
	codexStart(t, st, "0199-goal", root)
	if board := boardText(t, st); !strings.Contains(board, "active just now") {
		t.Fatalf("a session writing its transcript is active:\n%s", board)
	}
}

// The lsof path is what macOS uses; lsof prints the same fields on Linux, so it is checked here.
func TestHoldsThreadWithLsof(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof is not installed")
	}
	st, root, _, _ := setup(t)
	codexStart(t, st, "0199-open", root)
	defer func(old bool) { hasProc = old }(hasProc)
	hasProc = false
	if !holdsThread(os.Getpid(), "0199-open") || holdsThread(os.Getpid(), "0199-shut") {
		t.Fatal("holdsThread misreads lsof")
	}
	if !holdsThread(1<<30, "0199-shut") {
		t.Fatal("a process that cannot be listed must not count as having let go")
	}
}
