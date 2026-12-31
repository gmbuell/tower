# Better session intents

Approved by Garret on 2026-12-31.

**Why:** the board often shows Garret's last message instead of what a session is doing. In December, 69 Claude entries stayed that way: 50 because the first message after `tower done` replaced a good intent, 19 because the agent never stated one.

**Goals**
1. A prompt after `tower done` reopens the session but keeps its old intent, shown as `last: "…"` until the agent states a new one.
2. Until an intent is stated, show the session title Claude Code writes to its transcript (`ai-title`), else the first prompt line as before.
3. While the intent is missing or left over from finished work, each prompt adds one line asking the agent to run `tower intent`, unless it is a quick question.
4. `--help` and `-h` print usage for every command and do nothing else. `intent` and `done` reject text that starts with an unknown flag.

**Non-goals:** Codex thread names (25 of 63 sessions have one; the reminder covers Codex), noticing that a stated intent went stale in the middle of a task.

**Constraints:** no new hook events, so nothing to reinstall or re-approve in Codex. Records written by the previous version keep working. A hook never fails the agent.

**Approaches**
- *Keep the old intent, fall back to the title, remind at each prompt* (picked): fixes both causes where they happen.
- *Titles alone:* no agent cooperation needed, but a title never changes during a session, so long sessions go stale.
- *Block stopping until an intent is stated:* reliable, but costs an extra turn even for quick questions.

**Known risk:** the `ai-title` transcript entry is undocumented. If it changes, those sessions show the prompt again.
