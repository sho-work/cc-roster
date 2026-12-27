package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// liveFile is the content of ~/.claude/sessions/<pid>.json.
// Claude Code writes one for each running process and rewrites it whenever the status changes.
type liveFile struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	CWD             string `json:"cwd"`
	StartedAt       int64  `json:"startedAt"` // milliseconds
	Kind            string `json:"kind"`
	Entrypoint      string `json:"entrypoint"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt"`
	UpdatedAt       int64  `json:"updatedAt"`

	alive bool
}

// readLiveFiles reads the <pid>.json files in the sessions directory and checks whether each process is alive.
func readLiveFiles(dir string) ([]liveFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var files []liveFile
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSuffix(name, ".json")); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var lf liveFile
		if err := json.Unmarshal(b, &lf); err != nil || lf.PID == 0 || lf.SessionID == "" {
			continue
		}
		files = append(files, lf)
	}

	pids := make([]int, len(files))
	for i, f := range files {
		pids[i] = f.PID
	}
	starts, psErr := processStartTimes(pids)
	for i := range files {
		f := &files[i]
		if psErr != nil {
			// If ps is unavailable, only check for existence with signal 0.
			f.alive = pidExists(f.PID)
			continue
		}
		start, ok := starts[f.PID]
		f.alive = ok && sameStart(start, f.StartedAt)
	}
	return files, nil
}

// sameStart reports whether the process start time is close to the one recorded in the file.
// This avoids treating a session as alive when its PID has been reused by another process.
func sameStart(procStart time.Time, startedAtMs int64) bool {
	if startedAtMs == 0 {
		return true
	}
	d := procStart.Sub(time.UnixMilli(startedAtMs))
	if d < 0 {
		d = -d
	}
	return d < 2*time.Minute
}

func pidExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processStartTimes looks up the start times of live processes with ps.
// PIDs that are not found are left out of the result.
func processStartTimes(pids []int) (map[int]time.Time, error) {
	result := map[int]time.Time{}
	if len(pids) == 0 {
		return result, nil
	}
	list := make([]string, len(pids))
	for i, p := range pids {
		list[i] = strconv.Itoa(p)
	}
	cmd := exec.Command("ps", "-o", "pid=,lstart=", "-p", strings.Join(list, ","))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	out, err := cmd.Output()
	if err != nil {
		// ps exits with 1 if some PIDs are not found. Use whatever output there is.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, err
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(fields[1:6], " "), time.Local)
		if err != nil {
			continue
		}
		result[pid] = t
	}
	return result, nil
}
