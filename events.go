package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const eventFiles = 50

// Event is one line of the append-only history in events/<year>-<month>.jsonl.
// Session records only describe the present; this is what later analysis reads.
type Event struct {
	Time       time.Time      `json:"time"`
	Kind       string         `json:"kind"` // start, intent, warn, clear, done, end
	ID         string         `json:"id"`
	Agent      string         `json:"agent"`
	Sub        bool           `json:"sub,omitempty"`
	Repo       string         `json:"repo"`
	Worktree   string         `json:"worktree"`
	Intent     string         `json:"intent,omitempty"`
	Previous   string         `json:"previousIntent,omitempty"`
	Note       string         `json:"note,omitempty"`   // done: what the work achieved
	Next       string         `json:"next,omitempty"`   // done: what still needs doing
	Reason     string         `json:"reason,omitempty"` // start source, end reason, or how the intent was set
	Model      string         `json:"model,omitempty"`
	Transcript string         `json:"transcript,omitempty"`
	Dir        string         `json:"dir,omitempty"` // where the session was started
	Branch     string         `json:"branch,omitempty"`
	Head       string         `json:"head,omitempty"`
	Changed    *int           `json:"changedFiles,omitempty"`
	Overlaps   []EventOverlap `json:"overlaps,omitempty"`
	SameTree   int            `json:"sameTreeSessions,omitempty"`
}

type EventOverlap struct {
	Worktree    string   `json:"worktree"`
	Other       string   `json:"other"`
	OtherLive   bool     `json:"otherLive"`
	OtherIntent string   `json:"otherIntent,omitempty"`
	FileCount   int      `json:"fileCount"`
	Files       []string `json:"files"` // at most eventFiles of them
}

func newEvent(kind string, r *Record) *Event {
	return &Event{Time: time.Now(), Kind: kind, ID: r.ID, Agent: r.Agent, Sub: r.Sub, Repo: r.Repo,
		Worktree: r.Worktree, Intent: r.Intent, Model: r.Model, Transcript: r.Transcript, Dir: r.Dir}
}

// at adds what git knows about the event's worktree, when a sweep is available.
func (e *Event) at(wts []*Worktree) *Event {
	if w := findWorktree(wts, e.Worktree); w != nil {
		e.Branch, e.Head = w.Branch, w.Head
		if !w.Failed {
			n := len(w.Changed)
			e.Changed = &n
		}
	}
	return e
}

func (e *Event) overlaps(rs *RepoState, ovs []Overlap, sameTree []*Record) *Event {
	for _, o := range ovs {
		row := EventOverlap{Worktree: o.Mine.Path, Other: o.Other.Path, FileCount: len(o.Files), Files: o.Files}
		if len(row.Files) > eventFiles {
			row.Files = row.Files[:eventFiles]
		}
		if live := rs.liveIn(o.Other.Path); len(live) > 0 {
			row.OtherLive, row.OtherIntent = true, live[0].goal()
		} else {
			row.OtherIntent = rs.lastIntent(o.Other.Path)
		}
		e.Overlaps = append(e.Overlaps, row)
	}
	e.SameTree = len(sameTree)
	return e
}

// record appends the event as one line. On a local filesystem one O_APPEND write per event
// keeps concurrent writers from interleaving, whatever its size; NFS gives no such guarantee.
func (s *Store) record(e *Event) {
	line, err := json.Marshal(e)
	if err == nil {
		err = appendLine(filepath.Join(s.dir, "events", e.Time.Format("2006-01")+".jsonl"), append(line, '\n'))
	}
	if err != nil {
		s.logf("event log: %v", err)
	}
}

// resume is the shell command that reopens the event's session, or "" when its start directory is unknown.
func (e *Event) resume() string {
	if e.Dir == "" {
		return ""
	}
	command := "claude --resume "
	if e.Agent == "codex" {
		command = "codex resume "
	}
	return "cd " + shellQuote(e.Dir) + " && " + command + shellQuote(e.ID)
}

// shellQuote makes text one literal shell word, so pasting the command cannot run anything else.
func shellQuote(text string) string {
	special := func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-", r)
	}
	if text != "" && !strings.ContainsFunc(text, special) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// logNote is one `tower done` note, with the goals the agent stated since its previous one.
type logNote struct {
	Event
	Goals   []string `json:"goals,omitempty"`
	machine string
}

// cmdLog prints what agents reported with `tower done`, on this machine and, unless local, on every other,
// oldest first so the newest ends up next to the prompt.
// shortcut: prints the whole history; add a limit or a repo filter when it gets long.
func cmdLog(st *Store, out io.Writer, asJSON, local bool) error {
	notes, err := finished(st)
	if err != nil {
		return err
	}
	var others []answer
	if !local {
		ctx, cancel := context.WithTimeout(context.Background(), askBudget)
		defer cancel()
		others = ask(ctx, "log")
	}
	if asJSON {
		return printJSON(out, "notes", notes, others)
	}
	for _, m := range others {
		for _, n := range m.Notes {
			n.machine = m.Machine
			notes = append(notes, n)
		}
	}
	slices.SortStableFunc(notes, func(a, b logNote) int { return a.Time.Compare(b.Time) })
	for _, n := range notes {
		where, resumeOn := "", ""
		if len(others) > 0 {
			where = cmp.Or(n.machine, thisMachine()) + "  "
		}
		if n.machine != "" {
			resumeOn = " on " + n.machine
		}
		who := n.Agent
		if n.Sub {
			who += " subagent"
		}
		fmt.Fprintf(out, "%s  %s%s [%s]  %s\n", n.Time.Local().Format("2006-01-02 15:04"), where,
			filepath.Base(mainDir(n.Repo)), cmp.Or(n.Branch, "?"), who)
		for _, goal := range n.Goals {
			fmt.Fprintf(out, "  goal  %s\n", goal)
		}
		fmt.Fprintf(out, "  done  %s\n", n.Note)
		if n.Next != "" {
			fmt.Fprintf(out, "  next  %s\n", n.Next)
		}
		if resume := n.resume(); resume != "" {
			fmt.Fprintf(out, "  resume%s  %s\n", resumeOn, resume)
		}
	}
	if len(notes) == 0 {
		fmt.Fprintln(out, "tower: nothing finished yet")
	}
	for _, m := range others {
		if m.Error != "" {
			fmt.Fprintf(out, "%s: %s\n", m.Machine, m.Error)
		}
	}
	return nil
}

// finished reads this machine's notes, oldest first.
func finished(st *Store) ([]logNote, error) {
	// Files are monthly and Glob sorts, so this reads in time order.
	files, _ := filepath.Glob(filepath.Join(st.dir, "events", "*.jsonl"))
	notes := []logNote{}
	// Each note follows the goals the agent stated with `tower intent` since its previous note.
	// An intent taken from a prompt is left out: it may be a prompt the work never answered.
	goals := map[string][]string{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		for line := range bytes.Lines(data) {
			var e Event
			if json.Unmarshal(line, &e) != nil {
				continue
			}
			key := e.ID
			if e.Sub {
				key += "\x00" + e.Worktree
			}
			if e.Kind == "intent" && e.Reason == "command" && !slices.Contains(goals[key], e.Intent) {
				goals[key] = append(goals[key], e.Intent)
			}
			if e.Kind != "done" {
				continue
			}
			notes = append(notes, logNote{Event: e, Goals: goals[key]})
			delete(goals, key)
		}
	}
	return notes, nil
}
