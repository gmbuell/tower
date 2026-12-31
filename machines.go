package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// askBudget covers a slow answer. A machine that is off is given up on sooner, by ssh's ConnectTimeout.
const askBudget = 5 * time.Second

// answer is what another machine's board or log holds, or why there is none.
type answer struct {
	Machine string      `json:"machine"`
	Error   string      `json:"error,omitempty"`
	Repos   []boardRepo `json:"repos,omitempty"` // from tower board
	Notes   []logNote   `json:"notes,omitempty"` // from tower log
}

func thisMachine() string {
	name, _ := os.Hostname()
	name, _, _ = strings.Cut(name, ".")
	return name
}

// machines lists the other machines by SSH name, from ~/.config/tower/machines, one per line.
// This machine's own name is skipped, so every machine can have the same file.
func machines() []string {
	data, _ := os.ReadFile(filepath.Join(configDir("XDG_CONFIG_HOME", ".config"), "tower", "machines"))
	var names []string
	for line := range strings.Lines(string(data)) {
		if name := strings.TrimSpace(line); name != "" && !strings.HasPrefix(name, "#") && name != thisMachine() {
			names = append(names, name)
		}
	}
	return names
}

// ssh runs a command on another machine and returns what it prints.
var ssh = func(ctx context.Context, machine, command string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=1", "--", machine, command)
	cmd.WaitDelay = 100 * time.Millisecond
	return cmd.Output()
}

// ask runs a tower command on every other machine at once. The answers keep the order of the list.
// shortcut: tower must be at ~/.local/bin/tower on every machine; let the list name a path if one differs.
func ask(ctx context.Context, command string) []answer {
	names := machines()
	answers := make([]answer, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			a := &answers[i]
			// --local keeps the other machine from asking everyone in turn.
			out, err := ssh(ctx, name, ".local/bin/tower "+command+" --json --local")
			var exit *exec.ExitError
			switch {
			case errors.As(err, &exit) && exit.ExitCode() == 127:
				a.Error = "tower is not installed"
			case err != nil:
				a.Error = "no answer"
			case json.Unmarshal(out, a) != nil:
				*a = answer{Error: "its answer could not be read"}
			}
			a.Machine = name
		})
	}
	wg.Wait()
	return answers
}
