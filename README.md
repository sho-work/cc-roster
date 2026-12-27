# cc-roster

A CLI that lists your local Claude Code sessions, grouped by project (working directory).

```
~/Work/blog  (1 busy, 1 idle)
  ● busy     11/20 22:19  1a2b3c4d  Revise the draft post
  ○ idle     11/20 21:05  5e6f7a8b  Automate image compression

~/Work/shop-api  (1 idle)
  ○ idle     11/18 23:50  9c0d1e2f  [fix-login-a1b2c3] Fix the login bug
```

The columns are status, last activity, session ID (first 8 characters) and title. If a session has no title, its first prompt is shown instead. Sessions in worktrees created by Claude Code (`<repository>/.claude/worktrees/<name>`) are grouped under the original repository, with `[worktree name]` before the title.

## Install

```bash
go install github.com/sho-work/cc-roster@latest
```

Or build it from a clone:

```bash
go build -o cc-roster .
```

## Usage

```bash
cc-roster              # running sessions
cc-roster --all        # include ended sessions
cc-roster --since 7d   # running sessions, plus ended ones active in the last 7 days
cc-roster --json       # output JSON
```

`--since` takes a duration such as `7d`, `2w`, `36h` or `90m`, or a date such as `2026-11-15`.

To read from somewhere other than `~/.claude`, pass `--claude-dir` or set the `CLAUDE_CONFIG_DIR` environment variable.

## How status is determined

Claude Code keeps session information in two places (checked with v2.1.317). This is not a documented format, so it may change in future versions.

| Location | Contents |
| --- | --- |
| `~/.claude/sessions/<pid>.json` | One file per running process, with the session ID, working directory, title and status (`busy` / `idle`) |
| `~/.claude/projects/<encoded path>/<session ID>.jsonl` | The conversation transcript, with titles (`custom-title`, `ai-title`) and timestamps. The encoded path is the working directory with `/` and `.` replaced by `-` |

| Status | Condition |
| --- | --- |
| ● busy | The process in `<pid>.json` is alive and its status is `busy` |
| ○ idle | The process is alive and its status is `idle` |
| ○ running | The process is alive but no known status is recorded |
| · ended | The process has exited, or only the transcript remains |

- `ps` is used to check whether a process is alive. The start time from `ps` is also compared with `startedAt` in `<pid>.json`, so that a PID reused by another process is not mistaken for a live session.
- Last activity is the later of the last message in the transcript and the last update recorded in `<pid>.json`. The transcript's modification time is normally not used, because Claude Code can rewrite metadata such as titles without any new messages.
- Transcripts can approach 100MB, so only the first 2MB and the last 1MB are read.
