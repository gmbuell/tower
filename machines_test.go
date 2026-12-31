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
	"time"
)

// elsewhere lists this machine, "gpu", "bare" and "asleep" as machines. gpu answers from its own store,
// bare has no tower and asleep cannot be reached. It returns gpu's store and the commands gpu was sent.
func elsewhere(t *testing.T) (*Store, *[]string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "tower")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "machines"), "# mine\n"+thisMachine()+"\n\n  gpu\nbare\nasleep\n")
	gpu, sent := &Store{filepath.Join(t.TempDir(), "gpu")}, &[]string{}
	real := ssh
	t.Cleanup(func() { ssh = real })
	ssh = func(ctx context.Context, machine, command string) ([]byte, error) {
		var out bytes.Buffer
		switch machine {
		case "gpu":
			*sent = append(*sent, command)
			answer := cmdBoard
			if strings.Contains(command, " log ") {
				answer = cmdLog
			}
			err := answer(gpu, &out, true, true)
			return out.Bytes(), err
		case "bare":
			return nil, exec.Command("sh", "-c", "exit 127").Run()
		case "asleep":
			return nil, exec.Command("sh", "-c", "exit 255").Run()
		}
		t.Errorf("%q should not be asked", machine)
		return nil, io.EOF
	}
	return gpu, sent
}

func TestRemotesMatchAcrossSpellings(t *testing.T) {
	_, root, _, _ := setup(t)
	for url, want := range map[string]string{
		"git@github.com:gmbuell/tower.git":          "github.com/gmbuell/tower",
		"https://github.com/gmbuell/Tower":          "github.com/gmbuell/tower",
		"https://user:secret@github.com/gmbuell/t/": "github.com/gmbuell/t",
		"ssh://git@lumpsucker:2222/tower.git":       "lumpsucker/tower",
		"lumpsucker:tower.git":                      "lumpsucker/tower",
		"/srv/git/tower.git":                        "",
		"../tower":                                  "",
		"file:///srv/git/tower.git":                 "",
	} {
		run(t, root, "git", "config", "remote.origin.url", url)
		if got := strings.Join(remotes(ctx, filepath.Join(root, ".git")), " "); got != want {
			t.Errorf("remotes of %s = %q, want %q", url, got, want)
		}
	}
}

func TestBoardShowsEveryMachine(t *testing.T) {
	st, root, wt1, _ := setup(t)
	begin(t, st, "S", root, "fix the parser bug")
	if b := boardText(t, st); strings.Contains(b, "machines") {
		t.Fatalf("without a list of machines the board should be this machine's alone:\n%s", b)
	}
	gpu, sent := elsewhere(t)
	b := boardText(t, st)
	for _, want := range []string{"1 live sessions · 4 machines\n", "\ngpu: nothing in flight\n", "\nbare: tower is not installed\n", "\nasleep: no answer\n"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the board should have %q:\n%s", want, b)
		}
	}
	begin(t, gpu, "G", wt1, "train the model")
	b = boardText(t, st)
	if !strings.Contains(b, "2 live sessions") || !strings.Contains(b, "\ngpu\n  repo  ") || !strings.Contains(b, `"train the model"`) ||
		strings.Index(b, "fix the parser bug") > strings.Index(b, "\ngpu\n") {
		t.Fatalf("this machine should come first, then gpu's session under its name:\n%s", b)
	}
	var out bytes.Buffer
	if err := cmdBoard(st, &out, true, false); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Repos    []boardRepo
		Machines []answer
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Repos) != 1 || len(got.Machines) != 3 || len(got.Machines[0].Repos) != 1 || got.Machines[2].Error != "no answer" {
		t.Fatalf("board --json: %v\n%s", err, out.String())
	}
	asked := len(*sent)
	out.Reset()
	if err := cmdBoard(st, &out, false, true); err != nil || strings.Contains(out.String(), "gpu") || len(*sent) != asked {
		t.Fatalf("board --local should ask no other machine: %v\n%s", err, out.String())
	}
	for _, command := range *sent {
		if !strings.Contains(command, "--local") {
			t.Fatalf("a machine asked without --local would ask the others in turn: %q", command)
		}
	}
}

func TestLogMergesMachines(t *testing.T) {
	st, root, wt1, _ := setup(t)
	gpu, _ := elsewhere(t)
	begin(t, st, "S", root, "fix the parser bug")
	done(t, st, root, "Fixed the parser")
	begin(t, gpu, "G", wt1, "train the model")
	done(t, gpu, wt1, "Model trained")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "S")
	done(t, st, root, "Pushed main")
	var log bytes.Buffer
	if err := cmdLog(st, &log, false, false); err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, want := range []string{
		thisMachine() + "  repo [main]  claude\n  goal  fix the parser bug\n  done  Fixed the parser\n  resume  cd ",
		"gpu  repo [one]  claude\n  goal  train the model\n  done  Model trained\n  resume on gpu  cd ",
		"done  Pushed main\n", "asleep: no answer\n",
	} {
		i := strings.Index(log.String()[at:], want)
		if i < 0 {
			t.Fatalf("notes from every machine should be merged by time; %q is missing or out of order:\n%s", want, log.String())
		}
		at += i + len(want)
	}
	log.Reset()
	if err := cmdLog(st, &log, false, true); err != nil || strings.Contains(log.String(), "gpu") || strings.Contains(log.String(), thisMachine()) {
		t.Fatalf("log --local should be this machine's alone: %v\n%s", err, log.String())
	}
}

func TestSessionStartNamesSessionsOnOtherMachines(t *testing.T) {
	st, root, wt1, _ := setup(t)
	gpu, _ := elsewhere(t)
	begin(t, gpu, "G", wt1, "train the model")
	if told := hook(st, "SessionStart", "S", root, ""); strings.Contains(told, "train the model") || !strings.Contains(told, "on all machines") {
		t.Fatalf("a repo without a common remote is not known to be the same, got %q", told)
	}
	// Both stores see one clone here, so its remote is on both sides.
	run(t, root, "git", "remote", "add", "origin", "git@lumpsucker:repo.git")
	if told := hook(st, "SessionStart", "S", root, ""); !strings.Contains(told, "- gpu, ") || !strings.Contains(told, "train the model") {
		t.Fatalf("a session in the same repo on another machine should be named, got %q", told)
	}
	// A machine that never answers must not cost the agent its startup message.
	ssh = func(ctx context.Context, _, _ string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	began := time.Now()
	if told := hook(st, "SessionStart", "S", root, ""); !strings.Contains(told, "tower intent") || time.Since(began) > 2*hookBudget {
		t.Fatalf("got %q after %s", told, time.Since(began))
	}
}
