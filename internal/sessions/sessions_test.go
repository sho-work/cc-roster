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

// テストのプロセス自身を「動いている Claude Code」に見立てた ~/.claude を作る。
func setupClaudeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	starts, err := processStartTimes([]int{os.Getpid()})
	if err != nil {
		t.Skipf("ps が使えない: %v", err)
	}
	start, ok := starts[os.Getpid()]
	if !ok {
		t.Skip("テストのプロセスの起動時刻が引けない")
	}

	writeFile(t, filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", os.Getpid())), fmt.Sprintf(
		`{"pid":%d,"sessionId":"live-1","cwd":"/work/app","startedAt":%d,"name":"動いている題名","status":"busy","statusUpdatedAt":%d}`,
		os.Getpid(), start.UnixMilli(), start.UnixMilli()))
	// PID は生きていても、起動時刻が違う（PID が使い回された）もの。
	writeFile(t, filepath.Join(dir, "sessions", "1.json"),
		`{"pid":1,"sessionId":"stale-1","cwd":"/work/app","startedAt":1000,"status":"idle"}`)

	proj := filepath.Join(dir, "projects", "-work-app")
	writeFile(t, filepath.Join(proj, "live-1.jsonl"), jsonl(t,
		userLine("/work/app", start.Add(time.Hour).UTC().Format(time.RFC3339), "最初の依頼"),
	))
	writeFile(t, filepath.Join(proj, "ended-1.jsonl"), jsonl(t,
		map[string]any{"type": "queue-operation", "timestamp": "2026-11-18T09:00:00Z"},
		userLine("/work/app", "2026-11-18T09:00:01Z", "<system-reminder>x</system-reminder>\n\n  一行目\n二行目"),
		map[string]any{"type": "assistant", "cwd": "/work/app", "timestamp": "2026-11-18T09:05:00Z"},
		map[string]any{"type": "ai-title", "aiTitle": "自動の題名"},
		map[string]any{"type": "custom-title", "customTitle": "付けた題名"},
	))
	writeFile(t, filepath.Join(dir, "projects", "-work-app--claude-worktrees-wt-1", "ended-2.jsonl"), jsonl(t,
		userLine("/work/app/.claude/worktrees/wt-1", "2026-10-01T00:00:00Z",
			[]map[string]any{{"type": "text", "text": "<command-name>/review</command-name><command-args>42</command-args>"}}),
	))
	liveTranscriptTime = start.Add(time.Hour).Truncate(time.Second)
	return dir
}

// 動いているセッションの書き起こしの最後の時刻。状態の更新より新しくしてある。
var liveTranscriptTime time.Time

func TestLoadLiveOnly(t *testing.T) {
	dir := setupClaudeDir(t)
	list, err := Load(Options{ClaudeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("動いているセッションは 1 件のはず: %+v", list)
	}
	s := list[0]
	if s.ID != "live-1" || s.Status != StatusBusy || !s.Alive || s.PID != os.Getpid() {
		t.Errorf("動いているセッションが違う: %+v", s)
	}
	if s.Title != "動いている題名" || s.FirstPrompt != "最初の依頼" {
		t.Errorf("題名か最初の依頼が違う: %+v", s)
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
		t.Fatalf("4 件のはず: %+v", list)
	}

	if s := byID["stale-1"]; s.Alive || s.Status != StatusEnded {
		t.Errorf("PID が使い回されたものは終了のはず: %+v", s)
	}

	e := byID["ended-1"]
	if e.Status != StatusEnded || e.Title != "付けた題名" || e.FirstPrompt != "一行目" {
		t.Errorf("ended-1 が違う: %+v", e)
	}
	want, _ := time.Parse(time.RFC3339, "2026-11-18T09:05:00Z")
	if !e.LastActive.Equal(want) {
		t.Errorf("ended-1 の LastActive = %v, want %v", e.LastActive, want)
	}

	w := byID["ended-2"]
	if w.Project != "/work/app" || w.Worktree != "wt-1" || w.FirstPrompt != "/review 42" {
		t.Errorf("worktree のセッションが違う: %+v", w)
	}

	projects := GroupByProject(list)
	if len(projects) != 1 || projects[0].Path != "/work/app" || len(projects[0].Sessions) != 4 {
		t.Fatalf("1 つのプロジェクトにまとまるはず: %+v", projects)
	}
	if first := projects[0].Sessions[0]; first.ID != "live-1" {
		t.Errorf("動いているものが先頭のはず: %s", first.ID)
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
			t.Errorf("%s は since より古いので出ないはず", s.ID)
		}
	}
}

func TestPromptText(t *testing.T) {
	tests := []struct {
		name    string
		content any
		want    string
	}{
		{"文字列", "  \nこんにちは\n続き", "こんにちは"},
		{"ツールの結果", []map[string]any{{"type": "tool_result", "content": "x"}}, ""},
		{"ローカルコマンド", "<local-command-stdout>ok</local-command-stdout>", ""},
		{"予定したタスク", "<scheduled-task name=\"daily\" file=\"x\">\n本文", "scheduled-task: daily"},
		{"別のセッションから", "Background (from the session that started this one):\n背景\n\nTask:\nやること\n続き", "やること"},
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
	b.WriteString(jsonl(t, userLine("/work/big", "2026-11-01T00:00:00Z", "最初")))
	filler := jsonl(t, map[string]any{"type": "api-request-blob", "message": strings.Repeat("x", 1000)})
	for b.Len() < headBytes+tailBytes+500_000 {
		b.WriteString(filler)
	}
	b.WriteString(jsonl(t,
		map[string]any{"type": "assistant", "cwd": "/work/big", "timestamp": "2026-11-02T00:00:00Z"},
		map[string]any{"type": "custom-title", "customTitle": "大きい"},
	))
	writeFile(t, path, b.String())

	info, err := readTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := time.Parse(time.RFC3339, "2026-11-02T00:00:00Z")
	if info.FirstPrompt != "最初" || info.CustomTitle != "大きい" || !info.LastTimestamp.Equal(want) || info.CWD != "/work/big" {
		t.Errorf("大きいファイルの読み取りが違う: %+v", info)
	}
}
