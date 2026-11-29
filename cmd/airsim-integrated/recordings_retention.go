// 录音保留策略：按天数和总容量回收 /opt/airsim/recordings 里的通话录音。
//
// 之前没有任何清理，75 个文件就 97.8MB，按当前通话频率一年会到几个 GB。
// 这里只删自家命名（cloud-* / call-*）的文件，正在写的（10 分钟内修改过）
// 一律不动，每 6 小时跑一次。
package main

import (
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	recordingsDir     = "/opt/airsim/recordings"
	recordingsMinAge  = 10 * time.Minute
	recordingsDefault = 30 * 24 * time.Hour
)

func recordingKeepAge() time.Duration {
	if raw := os.Getenv("AIRSIM_RECORDING_DAYS"); raw != "" {
		if days, err := strconv.Atoi(raw); err == nil && days > 0 {
			return time.Duration(days) * 24 * time.Hour
		}
	}
	return recordingsDefault
}

func recordingMaxBytes() int64 {
	if raw := os.Getenv("AIRSIM_RECORDING_MAX_GB"); raw != "" {
		if gb, err := strconv.Atoi(raw); err == nil && gb > 0 {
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

type recordingFile struct {
	path string
	size int64
	mod  time.Time
}

// pruneRecordings 先按天数删，再按总容量删最旧的。返回删除的文件数。
func pruneRecordings(now time.Time) int {
	return pruneRecordingsIn(recordingsDir, now, recordingKeepAge(), recordingMaxBytes())
}

func pruneRecordingsIn(dir string, now time.Time, keepAge time.Duration, maxBytes int64) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var files []recordingFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !(strings.HasPrefix(name, "cloud-") || strings.HasPrefix(name, "call-")) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < recordingsMinAge {
			continue // 正在写或刚写完
		}
		files = append(files, recordingFile{path: filepath.Join(dir, name), size: info.Size(), mod: info.ModTime()})
	}
	if len(files) == 0 {
		return 0
	}
	var removed int
	var freed int64
	keep := files[:0]
	for _, f := range files {
		if now.Sub(f.mod) > keepAge {
			if os.Remove(f.path) == nil {
				removed++
				freed += f.size
			}
			continue
		}
		keep = append(keep, f)
	}
	files = keep

	var total int64
	for _, f := range files {
		total += f.size
	}
	sizeRemoved := 0
	if total > maxBytes {
		sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
		for _, f := range files {
			if total <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				total -= f.size
				removed++
				sizeRemoved++
				freed += f.size
			}
		}
	}
	if removed > 0 {
		log.Printf("recordings retention: removed %d file(s), freed %.1f MB, kept %d file(s) / %.1f MB",
			removed, float64(freed)/(1<<20), len(files)-sizeRemoved, float64(total)/(1<<20))
	}
	return removed
}
