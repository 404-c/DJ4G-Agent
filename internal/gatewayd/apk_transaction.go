package gatewayd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Keep the complete previous package in the worker's private tmpfs. For a
// local build the installer pins both files on the router's root filesystem.
// Files on removable storage are never trusted on their own.
func stagePreviousAPK(ctx context.Context, work string) (string, error) {
	tag := "v" + version
	name := assetFor(tag, true)
	dir := filepath.Join(work, "previous")
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0700); err != nil {
		return "", err
	}
	pkg := filepath.Join(dir, name)
	if buildSource == "local" {
		pins, err := os.ReadFile("/etc/airsim/local-apk.sha256")
		if err != nil {
			return "", errors.New("缺少本地构建回退校验清单")
		}
		for _, file := range []string{name, apkPEM} {
			dst := filepath.Join(dir, file)
			if file == apkPEM {
				dst = filepath.Join(dir, "keys", file)
			}
			if err := copyPinned(pins, file, filepath.Join("/mnt/be-data/qwrt404/dj4g-rollback", file), dst); err != nil {
				return "", err
			}
		}
	} else {
		base := releasePage + "/download/" + tag + "/"
		for _, f := range []struct {
			name string
			size int64
		}{{"SHA256SUMS", 65536}, {"SHA256SUMS.sig", 1024}, {name, 64 << 20}} {
			if err := downloadUpdate(ctx, base+f.name, filepath.Join(dir, f.name), f.size); err != nil {
				return "", err
			}
		}
		manifest, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
		if err != nil {
			return "", err
		}
		sig, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS.sig"))
		if err != nil {
			return "", err
		}
		key, err := updateVerifyKey()
		if err != nil {
			return "", err
		}
		if err = verifyUpdateManifest(key, manifest, sig); err != nil {
			return "", err
		}
		want, err := checksumFor(manifest, name)
		if err != nil {
			return "", err
		}
		if got, e := fileSHA(pkg); e != nil || got != want {
			return "", errors.New("旧包摘要不符")
		}
		if err = prepareAPKKey(ctx, manifest, dir, base); err != nil {
			return "", err
		}
	}
	if err := checkAPK(ctx, runUpdateCommand, pkg, tag); err != nil {
		return "", err
	}
	return pkg, nil
}

func copyPinned(pins []byte, name, src, dst string) error {
	want, err := checksumFor(pins, name)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(src)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 64<<20 {
		return errors.New("回退包不可用")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, 64<<20))
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		return errors.New("无法暂存回退包")
	}
	if got, e := fileSHA(dst); e != nil || got != want {
		return errors.New("回退包校验失败")
	}
	return nil
}

func replacePrivate(dst string, body []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".airsim-new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), dst)
}

func syncAPKFiles(root, data, want string, env []byte) error {
	conf := filepath.Join(root, "etc/airsim/agent.env")
	if err := replacePrivate(conf, env, 0600); err != nil {
		return err
	}
	if err := os.Remove(conf + ".apk-new"); err != nil && !os.IsNotExist(err) {
		return err
	}
	prefix := filepath.Join(root, "usr/libexec/airsim-agent.")
	v, err := os.ReadFile(prefix + "version")
	if err != nil || strings.TrimSpace(string(v)) != want {
		return errors.New("备份版本不匹配")
	}
	got, err := fileSHA(filepath.Join(root, "usr/bin/DJ4G-Agent"))
	if err != nil {
		return err
	}
	if root == "/" && q2Layout() {
		// Q2 leaves the system mirror outside apk ownership.
		body, e := os.ReadFile(integratedBinaryPath)
		if e != nil {
			return e
		}
		if e = replacePrivate(prefix+"bin", body, 0700); e != nil {
			return e
		}
	}
	if ref, e := fileSHA(prefix + "bin"); e != nil || ref != got {
		return errors.New("系统备份与网关不一致")
	}
	for _, ext := range []string{"bin", "md5", "version"} {
		content, e := os.ReadFile(prefix + ext)
		if e != nil {
			return e
		}
		dest := filepath.Join(data, ".airsim-agent."+ext)
		if e = replacePrivate(dest, content, 0600); e != nil {
			return e
		}
		if ext == "bin" {
			if digest, e := fileSHA(dest); e != nil || digest != got {
				return errors.New("数据备份校验失败")
			}
		}
	}
	return nil
}

// Do not recycle a service which may already have accepted a new call.
func runAPKTransaction(ctx context.Context, data, pkg, tag string, report func(string, string)) error {
	report("verifying", "正在验证完整回退包，电话服务仍在运行")
	prev, e := stagePreviousAPK(ctx, filepath.Dir(pkg))
	if e != nil {
		return fmt.Errorf("回退准备失败，未停止服务：%w", e)
	}
	for _, lock := range []string{"airsim-watchdog.flock", "airsim-mode.flock", "airsim-service.flock"} {
		f, err := updateFileLock("/var/run", lock)
		if err != nil {
			return err
		}
		defer f.Close()
	}
	const config = "/etc/airsim/agent.env"
	env, e := os.ReadFile(config)
	if e != nil || len(env) == 0 {
		return errors.New("无法备份配置")
	}
	if _, e = os.Lstat(config + ".apk-new"); !os.IsNotExist(e) {
		return errors.New("请先处理上次升级遗留的配置")
	}
	if err := replacePrivate(filepath.Join(filepath.Dir(pkg), "saved.env"), env, 0600); err != nil {
		return err
	}
	const pause = "/tmp/airsim-integrity.pause"
	stopGuard, e := os.OpenFile(pause, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return errors.New("设备正在维护")
	}
	stopGuard.Close()
	defer os.Remove(pause)
	_, webErr := os.Stat("/var/run/airsim-webphone/phone.sock")
	web := webErr == nil
	if e = stopServiceForUpdate(ctx); e != nil {
		return e
	}
	// Use an independent budget for recovery even if downloads used up the original deadline.
	recovery, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	apply := func(file, target string) error {
		guard, err := acquireManagementLockWait(recovery, data)
		if err != nil {
			return err
		}
		defer guard.Close()
		if web {
			if _, err = runUpdateCommand(recovery, "/etc/init.d/airsim-webphone", "stop"); err != nil {
				return errors.New("网页语音服务无法停止")
			}
		}
		if err = applyUpdatePackage(recovery, runUpdateCommand, func() error { return updatePreflight(recovery) }, report, file, target); err != nil {
			return err
		}
		if err = syncAPKFiles("/", data, strings.TrimPrefix(target, "v"), env); err != nil {
			return err
		}
		if web {
			if _, err = runUpdateCommand(recovery, "/etc/init.d/airsim-webphone", "start"); err != nil {
				return errors.New("网页语音未启动")
			}
			if err = waitWebSocket(recovery); err != nil {
				return err
			}
		}
		return nil
	}
	e = apply(pkg, tag)
	if e == nil {
		startServiceAfterUpdate(recovery)
		e = waitServiceVersion(recovery, strings.TrimPrefix(tag, "v"), 25*time.Second)
		if e == nil {
			return nil
		}
		if running, _ := updateServiceState(recovery, serviceStatusURL); running {
			if err := stopServiceForUpdate(recovery); err != nil {
				return errors.New("版本未确认且无法安全停止，未强制回退")
			}
		}
	}
	report("installing", "新版本未通过检查，正在恢复完整 APK")
	rb := apply(prev, "v"+version)
	if rb != nil {
		if body, err := os.ReadFile(config); err != nil || !bytes.Equal(body, env) {
			_ = replacePrivate(config, env, 0600)
		}
		if web {
			_, _ = runUpdateCommand(recovery, "/etc/init.d/airsim-webphone", "start")
		}
	}
	startServiceAfterUpdate(recovery)
	if rb == nil {
		rb = waitServiceBuild(recovery, version, buildSource, 25*time.Second)
	}
	if rb != nil {
		return fmt.Errorf("更新失败，整包恢复未确认：%w", rb)
	}
	return fmt.Errorf("%w，已恢复原 APK 并核对版本", e)
}

func waitWebSocket(ctx context.Context) error {
	for i := 0; i < 20; i++ {
		st, err := os.Stat("/var/run/airsim-webphone/phone.sock")
		if err == nil && st.Mode()&os.ModeSocket != 0 {
			if _, err = os.Stat("/etc/init.d/airsim-https"); os.IsNotExist(err) || st.Mode().Perm() == 0660 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return errors.New("网页语音套接字未就绪")
}
