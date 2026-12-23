package main

import (
	"os"
	"syscall"
)

// The helper acquires this lock before polling maintenance/idle. An operation
// already holding the control or submission mutex makes the poll report busy.
// Check after locking so no new dial/send can slip into the handoff window.
func modeChanging() bool { return modeLockHeld("/var/run/airsim-mode.flock") }
func modeLockHeld(path string) bool {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}
