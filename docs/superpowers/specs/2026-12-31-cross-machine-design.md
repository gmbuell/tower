# Tower across machines

Approved by Garret on 2026-12-31.

**Why:** agents run on several machines that share repos (nine are cloned on more than one), but each board shows only its own machine, and agents have no way to know there is more to see.

**Goals**
1. `~/.config/tower/machines` lists SSH names, one per line. The same file works on every machine: each skips its own name.
2. `tower board` and `tower log` ask every listed machine at once over SSH and show all of them. `--local` keeps to this machine. A machine that does not answer is named, and one that is asleep costs about a second.
3. At session start, an agent is told about live sessions on other machines in the same repo, matched by git remote, and that `tower board` covers every machine.

**Non-goals:** overlap warnings between machines (an SSH check on every prompt, and false alarms between clones at different commits), and remembering the state of a machine that is off.

**Approaches**
- *Ask over SSH when needed* (picked): no server, no background process, always current. Answers take about 0.2 s.
- *Send everything to lumpsucker:* remembers a sleeping machine's last state, but every hook depends on lumpsucker.
- *Sync the state directory:* process checks and git sweeps only work on the machine a session runs on.

**Known limit:** Codex's sandbox probably blocks SSH, so `tower board` run by a Codex agent may show "no answer". The startup message is unaffected, because hooks run outside the sandbox.
