package gatewayd

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPinnedRollbackCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fixture.apk")
	payload := []byte("local build")
	if err := os.WriteFile(src, payload, 0600); err != nil {
		t.Fatal(err)
	}
	pins := []byte(fmt.Sprintf("%x  fixture.apk\n", sha256.Sum256(payload)))
	if err := copyPinned(pins, "fixture.apk", src, src+".copy"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyPinned(pins, "fixture.apk", src, src+".bad"); err == nil {
		t.Fatal("accepted changed backup")
	}
}

func TestRestoreAPKFiles(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	for _, p := range []string{"usr/libexec", "usr/bin", "etc/airsim", "data"} {
		if err := os.MkdirAll(filepath.Join(root, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, v string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(v), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, ver := range []string{"new", "old"} {
		write("usr/libexec/airsim-agent.version", ver+"\n")
		write("usr/libexec/airsim-agent.md5", "fixture")
		write("usr/bin/DJ4G-Agent", ver)
		write("usr/libexec/airsim-agent.bin", "wrong")
		syncFiles := func() error { return syncAPKFiles(root, data, ver, []byte("personal settings")) }
		if syncFiles() == nil {
			t.Fatal("wrong binary accepted")
		}
		write("usr/libexec/airsim-agent.bin", ver)
		write("etc/airsim/agent.env.apk-new", "defaults")
		if err := syncFiles(); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{"etc/airsim/agent.env": "personal settings", "data/.airsim-agent.bin": ver, "data/.airsim-agent.version": ver + "\n", "data/.airsim-agent.md5": "fixture"} {
			f := filepath.Join(root, path)
			got, err := os.ReadFile(f)
			if err != nil || string(got) != want {
				t.Fatal(path, err)
			}
			if st, e := os.Stat(f); e != nil || st.Mode().Perm() != 0600 {
				t.Fatal("mode", path)
			}
		}
		if _, err := os.Stat(filepath.Join(root, "etc/airsim/agent.env.apk-new")); !os.IsNotExist(err) {
			t.Fatal("leftover defaults")
		}
	}
}

func TestAPKLayout(t *testing.T) {
	if packageForLayout("v0.1.2-r59", true, true) != "dj4g-agent-q2-0.1.2-r59.apk" || packageForLayout("v0.1.2-r59", true, false) != "dj4g-agent-0.1.2-r59.apk" {
		t.Fatal("wrong target")
	}
}
