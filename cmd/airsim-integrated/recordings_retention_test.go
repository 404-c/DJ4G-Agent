package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeRecording(t *testing.T, dir, name string, size int, mod time.Time) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	return path
}

const day = 24 * time.Hour

func TestPruneRecordingsKeepsRecentAndForeignFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := writeRecording(t, dir, "cloud-old.wav", 100, now.Add(-40*day))
	fresh := writeRecording(t, dir, "cloud-fresh.wav", 100, now.Add(-time.Hour))
	foreign := writeRecording(t, dir, "notes.txt", 100, now.Add(-40*day))
	active := writeRecording(t, dir, "cloud-active.wav", 100, now.Add(-time.Minute))

	pruneRecordingsIn(dir, now, 30*day, 20<<30)

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("expired recording was not removed")
	}
	for _, path := range []string{fresh, foreign, active} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s should have been kept: %v", filepath.Base(path), err)
		}
	}
}

func TestPruneRecordingsEnforcesSizeCapOldestFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldest := writeRecording(t, dir, "call-a.wav", 400, now.Add(-3*day))
	middle := writeRecording(t, dir, "call-b.wav", 400, now.Add(-2*day))
	newest := writeRecording(t, dir, "call-c.wav", 400, now.Add(-1*day))

	// 容量上限 800 字节：必须删掉最旧的 1 个（1 小时内的文件本来就不会参与）。
	if removed := pruneRecordingsIn(dir, now, 30*day, 800); removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatal("oldest recording should be removed first")
	}
	for _, path := range []string{middle, newest} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s should have been kept: %v", filepath.Base(path), err)
		}
	}
}

func TestPruneRecordingsSkipsActiveFileUnderCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	active := writeRecording(t, dir, "cloud-active.wav", 4000, now.Add(-time.Minute))
	if removed := pruneRecordingsIn(dir, now, 30*day, 100); removed != 0 {
		t.Fatalf("removed = %d, want 0 (file being written)", removed)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatal("active recording must never be removed")
	}
}
