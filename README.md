# tower

A board of agent sessions (Claude Code and Codex) across your git repos and machines. It warns, without blocking, when two worktrees of one repo change the same files.

## How it works

tower is a single Go binary with no daemon. Every invocation is short-lived and reads or writes files in a state directory, then asks git what each worktree changed.

```
Claude Code / Codex ──hooks──▶ tower hook <agent> ──▶ state dir ◀── tower board / check / intent
                                      │                                     │
                                      └──────────── git sweep ◀─────────────┘
```

- **Session records:** each agent session gets one JSON file in `sessions/`, holding its repo, worktree, start directory, intent, process ID and last prompt time. A subagent working in a different worktree gets its own record under the same session ID.
- **Liveness:** a session is live while its agent process exists, checked by PID plus process start time, read from `/proc` on Linux and from `ps` on macOS. If no process was found, it counts as live until 12 hours of quiet. Subagents live and end with their coordinator.
- **Codex threads:** Codex runs all of its sessions as threads of one background process that outlives its windows, so that process existing says nothing about one thread. A Codex session that keeps a transcript is live only while the process still has a file of its thread open (the thread's lock or transcript), read from `/proc/<pid>/fd` on Linux and from `lsof` on macOS. Closing a Codex window does not end its thread: Codex unloads an idle thread about a minute later, and a thread that is still working, on a goal for example, keeps running and stays on the board until it stops.
- **Intent:** what a session is doing, best source first: the line its agent stated with `tower intent`, the title Claude Code writes near the start of the session's transcript (`ai-title`, an undocumented entry), the first plain-text line of the prompt. A stated intent outlives `tower done`: when a new prompt reopens the session, it is shown as `last: "…"` until the agent states a new one.
- **Changed files:** per worktree, this is uncommitted and untracked files, plus everything committed since it branched from the main checkout's HEAD. Git runs with `GIT_OPTIONAL_LOCKS=0` so it never contends with an agent's own git commands.
- **Overlap:** two worktrees overlap when their changed-file lists intersect. A session's own worktree and its subagents' worktrees are one family and are never compared with each other.
- **Finished work:** `tower done` stores a one-line outcome on the session's record and in the event history. That session is left off the board until it gets a new intent or a new prompt, and a worktree whose sessions are all finished is left off with it. Overlap warnings still count its changed files.
- **Cleanup:** dead records are deleted during sweeps, except the newest one for a worktree that still has changes, which is kept as its "last intent". Repos whose directory is gone are forgotten.
- **Other machines:** `~/.config/tower/machines` (or `$XDG_CONFIG_HOME/tower/machines`) lists SSH names, one per line; `#` starts a comment line. Every machine can have the same file, because each skips its own host name. tower asks them all at once by running `~/.local/bin/tower` there over SSH, without prompting for a password. A machine that is off costs about a second and is shown as `no answer`. Clones on two machines count as the same repository when they share a git remote. Overlap warnings stay within one machine. Without the file, tower never leaves this machine.
- **State location:** `$TOWER_STATE_DIR`, else `$XDG_STATE_HOME/tower`, else `~/.local/state/tower`. It holds `sessions/`, `repos/`, `events/` and `tower.log`.

## Commands

| Feature | Command | What it does |
|---|---|---|
| Board | `tower` or `tower board` | Lists every known repo with live sessions or unmerged worktrees: worktree, branch, agent, intent, last activity (the last prompt, or a later write to the session's transcript), changed-file count, subagents nested under their session, idle worktrees, and `!` lines for overlaps. Work marked finished with `tower done` is left off. With other machines listed, it shows each machine's board under its name; `--local` keeps to this one. |
| Board as JSON | `tower board --json` | Same data as `{"repos": [...]}` for scripts. `staleIntent` marks an intent left from finished work. Other machines' boards are in `machines`, each with its `repos` or an `error`. |
| Overlap check | `tower check` (from inside a worktree) | Prints the full list of files this worktree's family shares with other worktrees, plus other live sessions in the same working tree. |
| Set intent | `tower intent "<one line>"` (inside an agent session) | Sets the session's one-line intent, cut at 140 characters. Needs `CLAUDE_CODE_SESSION_ID` or `CODEX_THREAD_ID` in the environment. Text that starts with `-` is refused, here and in `tower done`. |
| Register a subagent worktree | The same `tower intent` command, run from a different worktree than the session's | Creates a subagent record for that worktree under the session. |
| Finish work | `tower done "<one line>" [--next "<one line>"]` (inside an agent session, from the worktree the work was in) | Records what the work achieved, with the pull request link if there is one, cut at 280 characters, and takes it off the board. `--next` adds what still needs doing, cut at 140 characters. Fails if the session has no record in that worktree. |
| Log | `tower log` | Lists every `tower done` note with its time, repo, branch and agent, oldest first. Above each note are the goals the agent stated with `tower intent` since its previous note; an intent taken from a prompt is left out. Below it is the next step, if one was given, and the command that resumes the session: `cd <start directory> && claude --resume <session ID>`, or `codex resume <session ID>` for Codex. Notes recorded before tower kept the start directory have no such line. Notes from other machines are merged in by time and named, with `resume on <machine>`; `--local` leaves them out. `--json` prints `{"notes": [...]}`. |
| Install hooks | `tower install` | Adds hooks to `~/.claude/settings.json` and `~/.codex/hooks.json`, keeps other entries, and writes a timestamped backup. Codex needs `/hooks` approval afterwards. |
| Uninstall hooks | `tower uninstall` | Removes only tower's hook entries. |
| Usage text | `--help` or `-h` anywhere in a command, or any unknown command | Prints the command list and does nothing else. An unknown command exits with status 2. |

## Automatic behavior (via hooks)

These run through `tower hook claude|codex` once hooks are installed. A hook never fails the agent; errors go to `tower.log`.

| Hook event | What happens |
|---|---|
| `SessionStart` | Registers the session and tells the agent about tower, including `tower intent` and `tower done`, and about other live sessions in the same repo, on this machine and the others. |
| `UserPromptSubmit` | Refreshes the record and takes the first plain-text prompt line as a stand-in if the agent never stated an intent. Until the agent states one for its current work, each prompt asks it to run `tower intent`, unless it is a quick question. It also runs an overlap sweep and warns the agent only when the set of overlaps has changed. |
| `SubagentStart` | Tells the subagent it can register its own worktree with `tower intent` and report its outcome with `tower done`. |
| `SessionEnd` | Marks the session and its subagents as ended. |

**Event history:** every start, intent, warn, clear, done and end is appended to `events/<year>-<month>.jsonl` with the session's start directory, branch, HEAD, changed-file count and overlap details. `tower log` reads the done events; for the rest, open the files directly.
