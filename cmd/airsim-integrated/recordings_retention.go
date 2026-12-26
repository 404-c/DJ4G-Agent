package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"airsim.local/dj4g/internal/audio"
)

const (
	recordingsDir     = recordDir
	recordingsMinAge  = 10 * time.Minute
	recordingsDefault = 30 * 24 * time.Hour
)

func recordingKeepAge() time.Duration {
	if raw := os.Getenv("AIRSIM_RECORDING_DAYS"); raw != "" {
		if days, err := strconv.Atoi(raw); err == nil && days > 0 && days <= 36500 {
			return time.Duration(days) * 24 * time.Hour
		}
	}
	return recordingsDefault
}

func recordingMaxBytes() int64 {
	if raw := os.Getenv("AIRSIM_RECORDING_MAX_GB"); raw != "" {
		if gb, err := strconv.Atoi(raw); err == nil && gb > 0 && gb < 1<<30 {
			return int64(gb) << 30
		}
	}
	return int64(20) << 30
}

func runRecordingRetention() {
	// 启动后先等一会儿，避免和刚起来的语音路由/通话抢磁盘。
	time.Sleep(3 * time.Minute)
	pruneRecordings(time.Now())
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for now := range ticker.C {
		pruneRecordings(now)
	}
}

// Only complete WAVs exported by this build participate in automatic removal.
// A missing marker (including after an upgrade) protects the entire group.
const reserveBytes int64 = 64 << 20

var recordersInUse atomic.Int64
var libraryMu sync.Mutex
var recordingName = regexp.MustCompile(`^(cloud-)?call-[0-9]{6}(-(in|out)(-[0-9]+)?)?(-local|-remote)?\.wav$`)
var legacyName = regexp.MustCompile(`^(cloud|call)-[a-zA-Z0-9_-]+\.wav$`)

func markRecording(master string) {
	if master == "" {
		return
	}
	f, err := os.OpenFile(master+".managed", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_ = f.Close()
	}
}
func recordFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
func spaceForRecording(dir string) bool {
	free := recordFree(dir)
	return free < 0 || free > reserveBytes
}
func libraryBusy() bool {
	return recordersInUse.Load() != 0 || callActiveFlag.Load() || audio.SessionActive()
}

type recEntry struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	Stamp int64  `json:"stamp,string"`
}
type wavSet struct {
	Master     string
	Files      []recEntry
	Size       int64
	Time       int64
	Managed    bool
	Incomplete bool
}

func wavMaster(rel string) string {
	stem := strings.TrimSuffix(rel, ".wav")
	return strings.TrimSuffix(strings.TrimSuffix(stem, "-local"), "-remote") + ".wav"
}

// Walk at most one real calendar directory below the configured root.
// No user-supplied name is passed to Remove.
func scanLibrary(root string) ([]wavSet, error) {
	groups := map[string]*wavSet{}
	var scan func(string) error
	scan = func(sub string) error {
		entries, err := os.ReadDir(filepath.Join(root, sub))
		if err != nil {
			return err
		}
		for _, de := range entries {
			name := de.Name()
			if de.Type()&os.ModeSymlink != 0 {
				continue
			}
			if de.IsDir() {
				if sub == "" {
					if _, err := time.Parse("2006-01-02", name); err == nil {
						if err = scan(name); err != nil {
							return err
						}
					}
				}
				continue
			}
			if !recordingName.MatchString(name) && !(sub == "" && legacyName.MatchString(name)) {
				continue
			}
			info, err := de.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			rel := filepath.Join(sub, name)
			key := wavMaster(rel)
			g := groups[key]
			if g == nil {
				g = &wavSet{Master: key}
				groups[key] = g
			}
			g.Size += info.Size()
			g.Time = max(g.Time, info.ModTime().UnixNano())
			g.Files = append(g.Files, recEntry{rel, info.Size(), info.ModTime().Unix(), info.ModTime().UnixNano()})
		}
		return nil
	}
	if err := scan(""); err != nil {
		return nil, err
	}
	out := make([]wavSet, 0, len(groups))
	for _, g := range groups {
		m := filepath.Join(root, g.Master)
		if fi, err := os.Lstat(m + ".managed"); err == nil && fi.Mode().IsRegular() {
			g.Managed = true
		}
		stem := strings.TrimSuffix(m, ".wav")
		for _, suffix := range []string{".uplink.raw", ".downlink.raw", ".wav.tmp", "-local.wav.tmp", "-remote.wav.tmp"} {
			if _, err := os.Lstat(stem + suffix); !errors.Is(err, os.ErrNotExist) {
				g.Incomplete = true
				break
			}
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time == out[j].Time {
			return out[i].Master < out[j].Master
		}
		return out[i].Time < out[j].Time
	})
	return out, nil
}

func removeSet(root string, g wavSet) (int, error) {
	if g.Incomplete {
		return 0, errors.New("export in progress")
	}
	for _, f := range g.Files {
		fi, err := os.Lstat(filepath.Join(root, f.Name))
		if err != nil || !fi.Mode().IsRegular() || fi.ModTime().UnixNano() != f.Stamp || fi.Size() != f.Size {
			return 0, errors.New("library changed")
		}
	}
	for i, f := range g.Files {
		if err := os.Remove(filepath.Join(root, f.Name)); err != nil {
			return i, err
		}
	}
	if g.Managed {
		_ = os.Remove(filepath.Join(root, g.Master+".managed"))
	}
	return len(g.Files), nil
}

func pruneRecordings(now time.Time) int {
	if libraryBusy() {
		return 0
	}
	libraryMu.Lock()
	defer libraryMu.Unlock()
	return pruneLibrary(recordingsDir, now, recordingKeepAge(), recordingMaxBytes(), recordFree(recordingsDir), true)
}
func pruneRecordingsIn(dir string, now time.Time, age time.Duration, cap int64) int {
	return pruneLibrary(dir, now, age, cap, -1, false)
}
func pruneLibrary(dir string, now time.Time, age time.Duration, cap, free int64, onlyManaged bool) int {
	groups, err := scanLibrary(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, g := range groups {
		if !onlyManaged || g.Managed {
			total += g.Size
		}
	}
	removed := 0
	for _, g := range groups {
		if onlyManaged && libraryBusy() {
			break
		}
		elapsed := now.Sub(time.Unix(0, g.Time))
		if g.Incomplete || elapsed < recordingsMinAge || onlyManaged && !g.Managed {
			continue
		}
		if elapsed <= age && total <= cap && (free < 0 || free >= reserveBytes) {
			continue
		}
		n, err := removeSet(dir, g)
		removed += n
		if err != nil {
			break
		}
		total -= g.Size
		if free >= 0 {
			free += g.Size
		}
	}
	return removed
}

func libraryInfo(root string, groups []wavSet) map[string]any {
	files := []recEntry{}
	var total, protected int64
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		total += g.Size
		if !g.Managed {
			protected += g.Size
		}
		if !g.Incomplete {
			files = append(files, g.Files...)
		}
	}
	free := recordFree(root)
	// Two raw tracks plus the largest export (stereo master and two tracks).
	minutes := int64(-1)
	if free >= 0 {
		minutes = min(max(0, free-reserveBytes)/(96000*60), max(0, recordingMaxBytes()-(total-protected))/(64000*60))
	}
	return map[string]any{"ok": true, "files": files, "total": total, "free": free, "protected": protected, "minutes": minutes, "busy": libraryBusy(), "limit": recordingMaxBytes(), "days": int(recordingKeepAge() / (24 * time.Hour)), "revision": smsDigest(groups)[:32]}
}

func registerLibrary(mux *http.ServeMux, root string) {
	mux.HandleFunc("GET /maintenance/recordings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		libraryMu.Lock()
		defer libraryMu.Unlock()
		groups, err := scanLibrary(root)
		if err != nil {
			vWriteJSON(w, 200, map[string]string{"error": "录音目录不可用"})
			return
		}
		vWriteJSON(w, 200, libraryInfo(root, groups))
	})
	mux.HandleFunc("POST /maintenance/recordings/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name     string `json:"name"`
			All      bool   `json:"all"`
			Revision string `json:"revision"`
		}
		fail := func(msg string) { vWriteJSON(w, 200, map[string]string{"error": msg}) }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&in) != nil || in.All == (in.Name != "") || len(in.Revision) != 32 {
			fail("请刷新录音列表")
			return
		}
		libraryMu.Lock()
		defer libraryMu.Unlock()
		groups, err := scanLibrary(root)
		if err != nil || smsDigest(groups)[:32] != in.Revision {
			fail("录音列表已变化，请刷新后重试")
			return
		}
		removed := 0
		for _, g := range groups {
			if !in.All && g.Master != in.Name {
				continue
			}
			if libraryBusy() || g.Incomplete || r.Context().Err() != nil {
				fail("通话或录音处理中，已停止删除，请刷新")
				return
			}
			if _, err := removeSet(root, g); err != nil {
				fail("删除未完成，请刷新后核对")
				return
			}
			removed++
		}
		if removed == 0 {
			fail("录音不存在，请刷新")
			return
		}
		next, err := scanLibrary(root)
		if err != nil {
			fail("请刷新后核对")
			return
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "revision": smsDigest(next)[:32], "removed": removed})
	})
}
