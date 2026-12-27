package sessions

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	// Transcripts can approach 100MB, so only the head and tail are read.
	headBytes = 2 << 20
	tailBytes = 1 << 20
)

type transcriptInfo struct {
	Path          string
	CWD           string
	CustomTitle   string
	AITitle       string
	FirstPrompt   string
	LastTimestamp time.Time
	ModTime       time.Time
}

type transcriptLine struct {
	Type        string          `json:"type"`
	CWD         string          `json:"cwd"`
	Timestamp   string          `json:"timestamp"`
	CustomTitle string          `json:"customTitle"`
	AITitle     string          `json:"aiTitle"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
	Message     json.RawMessage `json:"message"`
}

// readTranscript reads the working directory, titles, first prompt and time of the
// last message from ~/.claude/projects/<name>/<sessionId>.jsonl.
func readTranscript(path string) (transcriptInfo, error) {
	info := transcriptInfo{Path: path}
	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return info, err
	}
	info.ModTime = st.ModTime()
	size := st.Size()

	head := make([]byte, min(size, headBytes))
	if _, err := io.ReadFull(f, head); err != nil {
		return info, err
	}
	// Skip the last line, which may be cut off, unless the whole file was read.
	info.scan(head, false, int64(len(head)) < size)

	if size > headBytes {
		off := max(size-tailBytes, headBytes)
		tail := make([]byte, size-off)
		if _, err := f.ReadAt(tail, off); err != nil && err != io.EOF {
			return info, err
		}
		info.scan(tail, true, false)
	}
	return info, nil
}

func (info *transcriptInfo) scan(buf []byte, dropFirst, dropLast bool) {
	lines := bytes.Split(buf, []byte("\n"))
	if dropFirst && len(lines) > 0 {
		lines = lines[1:]
	}
	if dropLast && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	for _, raw := range lines {
		if len(raw) == 0 {
			continue
		}
		var l transcriptLine
		if err := json.Unmarshal(raw, &l); err != nil {
			continue
		}
		info.apply(l)
	}
}

func (info *transcriptInfo) apply(l transcriptLine) {
	switch l.Type {
	case "custom-title":
		if l.CustomTitle != "" {
			info.CustomTitle = l.CustomTitle
		}
		return
	case "ai-title":
		if l.AITitle != "" {
			info.AITitle = l.AITitle
		}
		return
	}
	if l.IsSidechain {
		return
	}
	if l.CWD != "" {
		info.CWD = l.CWD
	}
	if l.Type != "user" && l.Type != "assistant" {
		return
	}
	if t, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil && t.After(info.LastTimestamp) {
		info.LastTimestamp = t
	}
	if l.Type == "user" && info.FirstPrompt == "" && !l.IsMeta {
		info.FirstPrompt = promptText(l.Message)
	}
}

var (
	reminderRe      = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	commandNameRe   = regexp.MustCompile(`<command-name>(.*?)</command-name>`)
	commandArgsRe   = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	scheduledTaskRe = regexp.MustCompile(`^\s*<scheduled-task name="([^"]*)"`)
)

// promptText extracts the text the user wrote from the message of a user line.
// It returns an empty string for tool results and lines Claude Code inserted itself.
func promptText(raw json.RawMessage) string {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil || len(m.Content) == 0 {
		return ""
	}

	var text string
	if err := json.Unmarshal(m.Content, &text); err != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			return ""
		}
		for _, b := range blocks {
			if b.Type == "text" {
				text = b.Text
				break
			}
		}
	}

	if name := commandNameRe.FindStringSubmatch(text); name != nil {
		s := name[1]
		if args := commandArgsRe.FindStringSubmatch(text); args != nil && strings.TrimSpace(args[1]) != "" {
			s += " " + strings.TrimSpace(args[1])
		}
		return oneLine(s)
	}
	text = reminderRe.ReplaceAllString(text, "")
	if strings.HasPrefix(strings.TrimSpace(text), "<local-command") {
		return ""
	}
	// For a scheduled task run, show the task name.
	if m := scheduledTaskRe.FindStringSubmatch(text); m != nil {
		return "scheduled-task: " + m[1]
	}
	// In a session started from another session, the request follows "Task:" after some background.
	if strings.Contains(oneLine(text), "(from the session that started this one)") {
		if _, task, ok := strings.Cut(text, "\nTask:"); ok {
			text = task
		}
	}
	return oneLine(text)
}

// oneLine returns the first non-blank line.
func oneLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
