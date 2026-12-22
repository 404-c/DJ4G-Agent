package audio

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CheckTools is read-only: discovering a sound card does not mean that its
// userspace scene manager survived a system update. Never launch a DSP probe
// from health/status requests.
func CheckTools() error {
	if qdc507Profile() && qdc507UAC() {
		if err := checkBaiwang("/sys/class/sound", "/dev/snd"); err != nil {
			return err
		}
	}
	return checkTools(exec.LookPath)
}

// 此固件不提供 /proc/asound/cards，按 ALSA 卡名检查实际录放节点，不打开设备。
func checkBaiwang(sys, dev string) error {
	paths, _ := filepath.Glob(filepath.Join(sys, "card*", "id"))
	for _, path := range paths {
		id, err := os.ReadFile(path)
		if err != nil || strings.TrimSpace(string(id)) != "Baiwang" {
			continue
		}
		card := strings.TrimPrefix(filepath.Base(filepath.Dir(path)), "card")
		for _, suffix := range []string{"c", "p"} {
			if _, err := os.Stat(filepath.Join(dev, "pcmC"+card+"D0"+suffix)); err != nil {
				return fmt.Errorf("Baiwang PCM %s unavailable", suffix)
			}
		}
		return nil
	}
	return fmt.Errorf("Baiwang sound card unavailable")
}

func checkTools(lookup func(string) (string, error)) error {
	if qdc507Profile() && qdc507UAC() {
		for _, tool := range []string{qdc507Arecord(), qdc507Aplay()} {
			if _, err := lookup(tool); err != nil {
				return fmt.Errorf("audio dependency unavailable: %s", tool)
			}
		}
		if UACOnly() {
			return nil
		}
	} else if UACOnly() {
		// 纯 UAC 模式只需要标准 ALSA 工具；不要求模组 adb/路由助手。
		for _, name := range []string{"arecord", "aplay"} {
			if _, err := lookup(name); err != nil {
				return fmt.Errorf("audio dependency unavailable: %s", name)
			}
		}
		return nil
	}
	if qdc507Profile() {
		tools := []string{qdc507Route, qdc507ADB, "/bin/bash"}
		if !qdc507UAC() {
			tools = append(tools, qdc507SplitPCM)
		}
		for _, name := range tools {
			if _, err := lookup(name); err != nil {
				return fmt.Errorf("audio dependency unavailable: %s", name)
			}
		}
		return nil
	}
	for _, name := range []string{"/usr/bin/mu300-at", "/usr/bin/mu300-voice", "mu300-audio-dsp", "pcmhost", "ctlset", "amixer", "aplay", "arecord"} {
		if _, err := lookup(name); err != nil {
			return fmt.Errorf("audio dependency unavailable: %s", name)
		}
	}
	return nil
}
