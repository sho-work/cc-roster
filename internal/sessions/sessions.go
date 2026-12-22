// Package sessions は、手元の Claude Code が ~/.claude に残したファイルから、
// セッションの一覧を組み立てる。
//
//   - ~/.claude/sessions/<pid>.json: 動いているプロセスごとのファイル。状態（busy / idle）と題名がある。
//   - ~/.claude/projects/<作業フォルダを - でつないだ名前>/<sessionId>.jsonl: 会話の書き起こし。
package sessions

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Status string

const (
	StatusBusy    Status = "busy"    // プロセスが生きていて、作業中
	StatusIdle    Status = "idle"    // プロセスが生きていて、入力を待っている
	StatusRunning Status = "running" // プロセスは生きているが、状態が書かれていない
	StatusEnded   Status = "ended"   // プロセスが終わっている
)

type Session struct {
	ID          string     `json:"sessionId"`
	Project     string     `json:"project"`
	CWD         string     `json:"cwd"`
	Worktree    string     `json:"worktree,omitempty"`
	Status      Status     `json:"status"`
	Alive       bool       `json:"alive"`
	PID         int        `json:"pid,omitempty"`
	Title       string     `json:"title,omitempty"`
	FirstPrompt string     `json:"firstPrompt,omitempty"`
	Entrypoint  string     `json:"entrypoint,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	LastActive  time.Time  `json:"lastActive"`
	Transcript  string     `json:"transcript,omitempty"`
}

// Label は一覧に出す名前。題名がなければ最初の依頼を使う。
func (s Session) Label() string {
	if s.Title != "" {
		return s.Title
	}
	return s.FirstPrompt
}

type Options struct {
	// ClaudeDir は ~/.claude の場所。
	ClaudeDir string
	// IncludeEnded が true なら、プロセスが終わったセッションも書き起こしから拾う。
	IncludeEnded bool
	// Since が 0 でなければ、それより前に最後に動いた、終わったセッションを除く。
	Since time.Time
}

// DefaultClaudeDir は CLAUDE_CONFIG_DIR があればそれを、なければ ~/.claude を返す。
func DefaultClaudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".claude"
	}
	return filepath.Join(home, ".claude")
}

func Load(opts Options) ([]Session, error) {
	live, err := readLiveFiles(filepath.Join(opts.ClaudeDir, "sessions"))
	if err != nil {
		return nil, err
	}

	// 生きているプロセスを優先する。同じセッションのファイルが 2 つあれば、生きているほうを使う。
	liveByID := map[string]liveFile{}
	for _, lf := range live {
		if prev, ok := liveByID[lf.SessionID]; ok && prev.alive && !lf.alive {
			continue
		}
		liveByID[lf.SessionID] = lf
	}

	projectsDir := filepath.Join(opts.ClaudeDir, "projects")
	var paths []string
	if opts.IncludeEnded {
		paths, _ = filepath.Glob(filepath.Join(projectsDir, "*", "*.jsonl"))
	} else {
		for id, lf := range liveByID {
			if !lf.alive {
				continue
			}
			found, _ := filepath.Glob(filepath.Join(projectsDir, "*", id+".jsonl"))
			paths = append(paths, found...)
		}
	}
	transcripts := readTranscripts(paths, opts.Since, liveByID)

	var result []Session
	seen := map[string]bool{}
	for id, lf := range liveByID {
		if !lf.alive && !opts.IncludeEnded {
			continue
		}
		s := fromLive(lf)
		if t, ok := transcripts[id]; ok {
			mergeTranscript(&s, t)
		}
		if !s.Alive && !opts.Since.IsZero() && s.LastActive.Before(opts.Since) {
			continue
		}
		result = append(result, s)
		seen[id] = true
	}
	for id, t := range transcripts {
		if seen[id] {
			continue
		}
		s := Session{ID: id, Status: StatusEnded}
		mergeTranscript(&s, t)
		if s.CWD == "" {
			s.CWD = filepath.Base(filepath.Dir(t.Path))
		}
		if !opts.Since.IsZero() && s.LastActive.Before(opts.Since) {
			continue
		}
		result = append(result, s)
	}

	for i := range result {
		result[i].Project, result[i].Worktree = splitWorktree(result[i].CWD)
	}
	return result, nil
}

// readTranscripts は書き起こしを並行して読む。キーはセッション ID。
// 終わったセッションで、ファイルの更新が since より古いものは読まずに飛ばす。
func readTranscripts(paths []string, since time.Time, live map[string]liveFile) map[string]transcriptInfo {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 8)
		out = map[string]transcriptInfo{}
	)
	for _, p := range paths {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !since.IsZero() && !live[id].alive {
			if st, err := os.Stat(p); err == nil && st.ModTime().Before(since) {
				continue
			}
		}
		wg.Add(1)
		go func(id, p string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			info, err := readTranscript(p)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			// 同じ ID の書き起こしが 2 か所にあれば、新しいほうを使う。
			if prev, ok := out[id]; ok && prev.ModTime.After(info.ModTime) {
				return
			}
			out[id] = info
		}(id, p)
	}
	wg.Wait()
	return out
}

func fromLive(lf liveFile) Session {
	s := Session{
		ID:         lf.SessionID,
		CWD:        lf.CWD,
		Alive:      lf.alive,
		Title:      lf.Name,
		Entrypoint: lf.Entrypoint,
		Status:     StatusEnded,
	}
	if lf.alive {
		s.PID = lf.PID
		switch Status(lf.Status) {
		case StatusBusy, StatusIdle:
			s.Status = Status(lf.Status)
		default:
			s.Status = StatusRunning
		}
	}
	if lf.StartedAt > 0 {
		t := time.UnixMilli(lf.StartedAt)
		s.StartedAt = &t
	}
	for _, ms := range []int64{lf.StatusUpdatedAt, lf.UpdatedAt, lf.StartedAt} {
		if t := time.UnixMilli(ms); ms > 0 && t.After(s.LastActive) {
			s.LastActive = t
		}
	}
	return s
}

func mergeTranscript(s *Session, t transcriptInfo) {
	s.Transcript = t.Path
	if s.CWD == "" {
		s.CWD = t.CWD
	}
	if s.Title == "" {
		s.Title = t.CustomTitle
	}
	if s.Title == "" {
		s.Title = t.AITitle
	}
	s.FirstPrompt = t.FirstPrompt
	last := t.LastTimestamp
	if last.IsZero() {
		last = t.ModTime
	}
	if last.After(s.LastActive) {
		s.LastActive = last.Local()
	}
}

const worktreeMarker = "/.claude/worktrees/"

// splitWorktree は、Claude Code が作った worktree の作業フォルダを、元のリポジトリと worktree の名前に分ける。
func splitWorktree(cwd string) (project, worktree string) {
	i := strings.Index(cwd, worktreeMarker)
	if i < 0 {
		return cwd, ""
	}
	rest := cwd[i+len(worktreeMarker):]
	name, _, _ := strings.Cut(rest, "/")
	return cwd[:i], name
}

type Project struct {
	Path       string    `json:"project"`
	Sessions   []Session `json:"sessions"`
	LastActive time.Time `json:"lastActive"`
}

func (p Project) Count(st Status) int {
	n := 0
	for _, s := range p.Sessions {
		if s.Status == st {
			n++
		}
	}
	return n
}

// GroupByProject はセッションをプロジェクトごとにまとめる。
// プロジェクトは最後に動いた順、プロジェクトの中は動いているものを先にして、最後に動いた順に並べる。
func GroupByProject(list []Session) []Project {
	byPath := map[string]*Project{}
	var order []string
	for _, s := range list {
		p, ok := byPath[s.Project]
		if !ok {
			p = &Project{Path: s.Project}
			byPath[s.Project] = p
			order = append(order, s.Project)
		}
		p.Sessions = append(p.Sessions, s)
		if s.LastActive.After(p.LastActive) {
			p.LastActive = s.LastActive
		}
	}

	projects := make([]Project, 0, len(order))
	for _, path := range order {
		p := byPath[path]
		sort.SliceStable(p.Sessions, func(i, j int) bool {
			a, b := p.Sessions[i], p.Sessions[j]
			if a.Alive != b.Alive {
				return a.Alive
			}
			return a.LastActive.After(b.LastActive)
		})
		projects = append(projects, *p)
	}
	sort.SliceStable(projects, func(i, j int) bool {
		return projects[i].LastActive.After(projects[j].LastActive)
	})
	return projects
}
