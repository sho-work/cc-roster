package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jsonl(t *testing.T, lines ...any) string {
	t.Helper()
	var b strings.Builder
	for _, l := range lines {
		s, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(s)
		b.WriteByte('\n')
	}
	return b.String()
}

func userLine(cwd, ts string, content any) map[string]any {
	return map[string]any{
		"type": "user", "cwd": cwd, "timestamp": ts,
		"message": map[string]any{"role": "user", "content": content},
	}
}

// setupClaudeDir creates a ~/.claude in which the test process itself stands in for a running Claude Code.
func setupClaudeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	starts, err := processStartTimes([]int{os.Getpid()})
	if err != nil {
		t.Skipf("ps is unavailable: %v", err)
	}
	start, ok := starts[os.Getpid()]
	if !ok {
		t.Skip("cannot look up the start time of the test process")
	}

	writeFile(t, filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", os.Getpid())), fmt.Sprintf(
		`{"pid":%d,"sessionId":"live-1","cwd":"/work/app","startedAt":%d,"name":"live title","status":"busy","statusUpdatedAt":%d}`,
		os.Getpid(), start.UnixMilli(), start.UnixMilli()))
	// The PID is alive but the start time differs (the PID was reused).
	writeFile(t, filepath.Join(dir, "sessions", "1.json"),
		`{"pid":1,"sessionId":"stale-1","cwd":"/work/app","startedAt":1000,"status":"idle"}`)

	proj := filepath.Join(dir, "projects", "-work-app")
	writeFile(t, filepath.Join(proj, "live-1.jsonl"), jsonl(t,
		userLine("/work/app", start.Add(time.Hour).UTC().Format(time.RFC3339), "first prompt"),
	))
	writeFile(t, filepath.Join(proj, "ended-1.jsonl"), jsonl(t,
		map[string]any{"type": "queue-operation", "timestamp": "2026-11-18T09:00:00Z"},
		userLine("/work/app", "2026-11-18T09:00:01Z", "<system-reminder>x</system-reminder>\n\n  line one\nline two"),
		map[string]any{"type": "assistant", "cwd": "/work/app", "timestamp": "2026-11-18T09:05:00Z"},
		map[string]any{"type": "ai-title", "aiTitle": "auto title"},
		map[string]any{"type": "custom-title", "customTitle": "custom title"},
	))
	writeFile(t, filepath.Join(dir, "projects", "-work-app--claude-worktrees-wt-1", "ended-2.jsonl"), jsonl(t,
		userLine("/work/app/.claude/worktrees/wt-1", "2026-10-01T00:00:00Z",
			[]map[string]any{{"type": "text", "text": "<command-name>/review</command-name><command-args>42</command-args>"}}),
	))
	liveTranscriptTime = start.Add(time.Hour).Truncate(time.Second)
	return dir
}

// liveTranscriptTime is the time of the last message in the live session's transcript, set later than its status update.
var liveTranscriptTime time.Time

func TestLoadLiveOnly(t *testing.T) {
	dir := setupClaudeDir(t)
	list, err := Load(Options{ClaudeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want 1 live session: %+v", list)
	}
	s := list[0]
	if s.ID != "live-1" || s.Status != StatusBusy || !s.Alive || s.PID != os.Getpid() {
		t.Errorf("unexpected live session: %+v", s)
	}
	if s.Title != "live title" || s.FirstPrompt != "first prompt" {
		t.Errorf("unexpected title or first prompt: %+v", s)
	}
	if !s.LastActive.Equal(liveTranscriptTime) {
		t.Errorf("LastActive = %v, want %v", s.LastActive, liveTranscriptTime)
	}
}

func TestLoadAll(t *testing.T) {
	dir := setupClaudeDir(t)
	list, err := Load(Options{ClaudeDir: dir, IncludeEnded: true})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Session{}
	for _, s := range list {
		byID[s.ID] = s
	}
	if len(byID) != 4 {
		t.Fatalf("want 4 sessions: %+v", list)
	}

	if s := byID["stale-1"]; s.Alive || s.Status != StatusEnded {
		t.Errorf("a session with a reused PID should be ended: %+v", s)
	}

	e := byID["ended-1"]
	if e.Status != StatusEnded || e.Title != "custom title" || e.FirstPrompt != "line one" {
		t.Errorf("unexpected ended-1: %+v", e)
	}
	want, _ := time.Parse(time.RFC3339, "2026-11-18T09:05:00Z")
	if !e.LastActive.Equal(want) {
		t.Errorf("ended-1 LastActive = %v, want %v", e.LastActive, want)
	}

	w := byID["ended-2"]
	if w.Project != "/work/app" || w.Worktree != "wt-1" || w.FirstPrompt != "/review 42" {
		t.Errorf("unexpected worktree session: %+v", w)
	}

	projects := GroupByProject(list)
	if len(projects) != 1 || projects[0].Path != "/work/app" || len(projects[0].Sessions) != 4 {
		t.Fatalf("want a single project: %+v", projects)
	}
	if first := projects[0].Sessions[0]; first.ID != "live-1" {
		t.Errorf("the live session should come first, got %s", first.ID)
	}
}

func TestLoadSince(t *testing.T) {
	dir := setupClaudeDir(t)
	since, _ := time.Parse(time.RFC3339, "2026-11-01T00:00:00Z")
	list, err := Load(Options{ClaudeDir: dir, IncludeEnded: true, Since: since})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == "ended-2" || s.ID == "stale-1" {
			t.Errorf("%s is older than since and should be excluded", s.ID)
		}
	}
}

func TestPromptText(t *testing.T) {
	tests := []struct {
		name    string
		content any
		want    string
	}{
		{"string", "  \nhello\nmore", "hello"},
		{"tool result", []map[string]any{{"type": "tool_result", "content": "x"}}, ""},
		{"local command", "<local-command-stdout>ok</local-command-stdout>", ""},
		{"scheduled task", "<scheduled-task name=\"daily\" file=\"x\">\nbody", "scheduled-task: daily"},
		{"from another session", "Background (from the session that started this one):\nbackground\n\nTask:\ndo this\nmore", "do this"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"content": tt.content})
			if got := promptText(raw); got != tt.want {
				t.Errorf("promptText = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadTranscriptLargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.jsonl")
	var b strings.Builder
	b.WriteString(jsonl(t, userLine("/work/big", "2026-11-01T00:00:00Z", "first")))
	filler := jsonl(t, map[string]any{"type": "api-request-blob", "message": strings.Repeat("x", 1000)})
	for b.Len() < headBytes+tailBytes+500_000 {
		b.WriteString(filler)
	}
	b.WriteString(jsonl(t,
		map[string]any{"type": "assistant", "cwd": "/work/big", "timestamp": "2026-11-02T00:00:00Z"},
		map[string]any{"type": "custom-title", "customTitle": "big title"},
	))
	writeFile(t, path, b.String())

	info, err := readTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := time.Parse(time.RFC3339, "2026-11-02T00:00:00Z")
	if info.FirstPrompt != "first" || info.CustomTitle != "big title" || !info.LastTimestamp.Equal(want) || info.CWD != "/work/big" {
		t.Errorf("unexpected result for a large file: %+v", info)
	}
}
