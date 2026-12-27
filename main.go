// cc-roster lists local Claude Code sessions, grouped by project (working directory).
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sho-work/cc-roster/internal/sessions"
)

const usage = `Usage: cc-roster [list] [options]

Lists Claude Code sessions, grouped by project (working directory).
By default, only running sessions are shown.

Options:
  -a, --all               include ended sessions (those with only a transcript left)
      --since <when>      include ended sessions active since then (7d, 36h, 90m, 2w, 2026-11-15)
      --json              output JSON
      --claude-dir <dir>  Claude Code config directory (default: $CLAUDE_CONFIG_DIR or ~/.claude)
      --no-color          disable colors
  -h, --help              show this help
`

func main() {
	if err := run(os.Args[1:], os.Stdout, time.Now()); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "cc-roster:", err)
		os.Exit(2)
	}
}

func run(args []string, stdout io.Writer, now time.Time) error {
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}

	fs := flag.NewFlagSet("cc-roster", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var (
		all       bool
		since     string
		asJSON    bool
		claudeDir string
		noColor   bool
	)
	fs.BoolVar(&all, "all", false, "")
	fs.BoolVar(&all, "a", false, "")
	fs.StringVar(&since, "since", "", "")
	fs.BoolVar(&asJSON, "json", false, "")
	fs.StringVar(&claudeDir, "claude-dir", sessions.DefaultClaudeDir(), "")
	fs.BoolVar(&noColor, "no-color", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unknown command: %s", fs.Arg(0))
	}

	opts := sessions.Options{ClaudeDir: claudeDir, IncludeEnded: all}
	if since != "" {
		t, err := parseSince(since, now)
		if err != nil {
			return err
		}
		opts.Since = t
		opts.IncludeEnded = true
	}

	list, err := sessions.Load(opts)
	if err != nil {
		return err
	}
	projects := sessions.GroupByProject(list)

	if asJSON {
		if projects == nil {
			projects = []sessions.Project{}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(projects)
	}

	p := printer{w: stdout, now: now, color: !noColor && useColor(stdout)}
	p.print(projects, opts.IncludeEnded)
	return nil
}

// parseSince converts a duration such as "7d", "36h" or "2w", or a date such as "2026-11-15", to a point in time.
func parseSince(s string, now time.Time) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	if n := len(s); n >= 2 {
		if v, err := strconv.Atoi(s[:n-1]); err == nil && v >= 0 {
			switch s[n-1] {
			case 'd':
				return now.AddDate(0, 0, -v), nil
			case 'w':
				return now.AddDate(0, 0, -7*v), nil
			}
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since value: %q (examples: 7d, 36h, 2026-11-15)", s)
}

func useColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

type printer struct {
	w     io.Writer
	now   time.Time
	color bool
}

const (
	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiCyan   = "\x1b[36m"
)

func (p printer) paint(code, s string) string {
	if !p.color {
		return s
	}
	return code + s + ansiReset
}

// Mark and label for each status. Labels are padded to a display width of 7.
var statusView = map[sessions.Status]struct{ mark, label, color string }{
	sessions.StatusBusy:    {"●", "busy   ", ansiGreen},
	sessions.StatusIdle:    {"○", "idle   ", ansiYellow},
	sessions.StatusRunning: {"○", "running", ansiYellow},
	sessions.StatusEnded:   {"·", "ended  ", ansiDim},
}

func (p printer) print(projects []sessions.Project, includeEnded bool) {
	if len(projects) == 0 {
		if includeEnded {
			fmt.Fprintln(p.w, "No sessions.")
		} else {
			fmt.Fprintln(p.w, "No running sessions (use --all to include ended ones).")
		}
		return
	}

	home, _ := os.UserHomeDir()
	for i, proj := range projects {
		if i > 0 {
			fmt.Fprintln(p.w)
		}
		fmt.Fprintf(p.w, "%s  %s\n", p.paint(ansiBold, shortenHome(proj.Path, home)), p.paint(ansiDim, counts(proj)))
		for _, s := range proj.Sessions {
			v := statusView[s.Status]
			label := truncate(s.Label(), 60)
			if label == "" {
				label = p.paint(ansiDim, "(untitled)")
			}
			if s.Worktree != "" {
				label = p.paint(ansiCyan, "["+s.Worktree+"]") + " " + label
			}
			fmt.Fprintf(p.w, "  %s %s  %s  %s  %s\n",
				p.paint(v.color, v.mark),
				p.paint(v.color, v.label),
				p.paint(ansiDim, p.formatTime(s.LastActive)),
				p.paint(ansiDim, shortID(s.ID)),
				label,
			)
		}
	}
}

func counts(proj sessions.Project) string {
	var parts []string
	for _, c := range []struct {
		st   sessions.Status
		name string
	}{
		{sessions.StatusBusy, "busy"},
		{sessions.StatusIdle, "idle"},
		{sessions.StatusRunning, "running"},
		{sessions.StatusEnded, "ended"},
	} {
		if n := proj.Count(c.st); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, c.name))
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// formatTime renders times in the current year as "11/20 22:12" and others as "2025/11/20" (width 11).
func (p printer) formatTime(t time.Time) string {
	if t.IsZero() {
		return fmt.Sprintf("%-11s", "-")
	}
	t = t.In(p.now.Location())
	if t.Year() == p.now.Year() {
		return t.Format("01/02 15:04")
	}
	return t.Format("2006/01/02 ")
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return fmt.Sprintf("%-8s", id)
}

func shortenHome(path, home string) string {
	if home != "" && (path == home || strings.HasPrefix(path, home+"/")) {
		return "~" + path[len(home):]
	}
	return path
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
