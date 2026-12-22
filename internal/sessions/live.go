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

// liveFile は ~/.claude/sessions/<pid>.json の中身。
// Claude Code は動いているプロセスごとにこのファイルを書き、状態が変わるたびに書き直す。
type liveFile struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	CWD             string `json:"cwd"`
	StartedAt       int64  `json:"startedAt"` // ミリ秒
	Kind            string `json:"kind"`
	Entrypoint      string `json:"entrypoint"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	StatusUpdatedAt int64  `json:"statusUpdatedAt"`
	UpdatedAt       int64  `json:"updatedAt"`

	alive bool
}

// readLiveFiles は sessions ディレクトリの <pid>.json を読み、プロセスが生きているかを調べる。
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
			// ps が使えないときは、シグナル 0 で生きているかだけを見る。
			f.alive = pidExists(f.PID)
			continue
		}
		start, ok := starts[f.PID]
		f.alive = ok && sameStart(start, f.StartedAt)
	}
	return files, nil
}

// sameStart は、プロセスの起動時刻とファイルに書かれた起動時刻が近いかを見る。
// PID が別のプロセスに使い回されたときに、生きていると取り違えないため。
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

// processStartTimes は ps で、生きているプロセスの起動時刻を引く。
// 見つからない PID は結果に入らない。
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
		// 見つからない PID があると ps は 1 で終わる。出力があればそれを使う。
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
