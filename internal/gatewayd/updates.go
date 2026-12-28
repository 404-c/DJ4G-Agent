package gatewayd

// Release checks are independent of the phone service. Installation is explicit,
// serialized, signed, and only allowed with the phone service stopped.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const updateInterval = 6 * time.Hour

// 本机管理接口：服务停止时不可达，正是允许安装的状态。
var serviceStatusURL = "http://127.0.0.1:7581/status"

type updatePolicy struct {
	Automatic bool `json:"automatic"`
	Previews  bool `json:"previews"`
}
type updateCache struct {
	APK       bool           `json:"apk,omitempty"`
	CheckedAt time.Time      `json:"checked_at"`
	Previews  bool           `json:"previews"`
	Result    map[string]any `json:"result,omitempty"`
	Error     string         `json:"error,omitempty"`
}

func (c updateCache) compatible() bool {
	return c.APK == usesAPK() && (!c.APK || c.Result == nil || c.Result["package_format"] == "APK")
}

type updateJob struct {
	Phase     string    `json:"phase"`
	Target    string    `json:"target,omitempty"`
	Message   string    `json:"message"`
	UpdatedAt time.Time `json:"updated_at"`
}

func updateRead(data, name string, value any) error {
	b, e := os.ReadFile(filepath.Join(data, name))
	if e != nil {
		return e
	}
	return json.Unmarshal(b, value)
}
func updateWrite(data, name string, value any) error {
	if e := os.MkdirAll(data, 0700); e != nil {
		return e
	}
	b, e := json.Marshal(value)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(data, ".update-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(b); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(data, name))
}
func updatePolicyRead(data string) (updatePolicy, error) {
	p := updatePolicy{Automatic: true, Previews: true}
	e := updateRead(data, "update-policy.json", &p)
	if errors.Is(e, os.ErrNotExist) {
		e = nil
	}
	return p, e
}
func updateFileLock(data, name string) (*os.File, error) {
	if e := os.MkdirAll(data, 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(filepath.Join(data, name), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, errors.New("另一项更新操作正在进行，请稍后再试")
	}
	return f, nil
}
func checkUpdatesCached(ctx context.Context, data string, previews, force bool) (map[string]any, error) {
	lock, e := updateFileLock(data, "update-check.lock")
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	var cache updateCache
	if !force && updateRead(data, "update-cache.json", &cache) == nil && cache.compatible() && cache.Previews == previews && time.Since(cache.CheckedAt) >= 0 && time.Since(cache.CheckedAt) < updateInterval {
		return cache.Result, nil
	}
	r, e := checkUpdates(ctx, previews)
	cache = updateCache{APK: usesAPK(), CheckedAt: time.Now().UTC(), Previews: previews, Result: r}
	if e != nil {
		cache.Error = e.Error()
	}
	if err := updateWrite(data, "update-cache.json", cache); err != nil {
		return nil, errors.New("无法保存更新检查结果")
	}
	return r, e
}
func updateMonitor(ctx context.Context, data string) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		p, e := updatePolicyRead(data)
		if e == nil && p.Automatic {
			_, _ = checkUpdatesCached(ctx, data, p.Previews, false)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func updateStatus(data string) map[string]any {
	p, e := updatePolicyRead(data)
	if e != nil {
		return map[string]any{"error": "无法读取更新偏好"}
	}
	var cache updateCache
	_ = updateRead(data, "update-cache.json", &cache)
	if !cache.compatible() {
		cache = updateCache{}
	}
	if cache.Result != nil {
		cache.Result["current"] = version
		if latest, ok := cache.Result["latest"].(string); ok {
			switch {
			case canOffer(latest, version):
				cache.Result["status"] = "available"
			case newer(version, latest):
				cache.Result["status"] = "ahead"
			default:
				cache.Result["status"] = "current"
			}
		}
	}
	j := updateJob{Phase: "idle", Message: "尚未执行升级"}
	_ = updateRead(data, "update-job.json", &j)
	lock, err := updateFileLock(data, "update-install.lock")
	busy := err != nil
	if lock != nil {
		lock.Close()
	}
	if !busy && j.Phase != "idle" && j.Phase != "succeeded" && j.Phase != "failed" {
		j.Phase = "interrupted"
		j.Message = "上次更新中断，请检查已安装版本；不会自动重试"
	}
	return map[string]any{"ok": true, "policy": p, "cache": cache, "job": j, "busy": busy, "current": version, "package_format": formatName(usesAPK()), "build_source": buildSource}
}
func runUpdateCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...)
	return c.Output()
}

// 安装前确认本机满足系统包管理器的安装条件，并要求电话服务已停止：管理接口可达即
// 拒绝（避免通话/音频中替换二进制），连接失败说明服务已停，继续安装。
func updatePreflight(ctx context.Context) error {
	if err := validateUpdatePlatform(ctx, runUpdateCommand, exec.LookPath); err != nil {
		return err
	}
	// 集成版里更新工作进程会先停服务再安装；这里只要求“没有正在进行的通话/音频”，
	// 而不是要求服务已经停止（服务若已停，探测连接失败也视为可更新）。
	if running, idle := updateServiceState(ctx, serviceStatusURL); running && !idle {
		return errors.New("当前有通话或音频活动，请结束后再更新；更新会自动停止并重启电话服务")
	}
	return nil
}

// updateServiceState 探测本机管理接口：running 表示服务仍在响应；
// idle 仅在响应明确显示无通话、无音频活动时为 true。连接失败视为服务已停止。
func updateServiceState(ctx context.Context, raw string) (running, idle bool) {
	req, e := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if e != nil {
		return false, true
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, e := client.Do(req)
	if e != nil {
		return false, true
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if e != nil {
		return true, false
	}
	var s struct {
		CallActive *bool `json:"call_active"`
		Audio      struct {
			Active *bool `json:"active"`
		} `json:"audio"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(b, &s) != nil || s.CallActive == nil || s.Audio.Active == nil {
		return true, false
	}
	return true, !*s.CallActive && !*s.Audio.Active
}

// Recheck right before stopping. A call may have arrived during download,
// signature verification, or backup. The second endpoint also guards SMS,
// PCM prewarm, track export, and call slots not yet retired by the poller.
func requireIdleForUpdate(ctx context.Context, statusURL, idleURL string) error {
	if running, idle := updateServiceState(ctx, statusURL); !running || !idle {
		return errors.New("电话服务忙或状态未知，未停止服务")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, idleURL, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return errors.New("无法确认空闲状态，更新已取消")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("通话、录音或短信处理中，请稍后再更新")
	}
	return nil
}

func stopServiceForUpdate(ctx context.Context) error {
	if err := requireIdleForUpdate(ctx, serviceStatusURL, "http://127.0.0.1:8575/maintenance/idle"); err != nil {
		return err
	}
	if _, err := runUpdateCommand(ctx, "/etc/init.d/DJ4G-Agent", "stop"); err != nil {
		return errors.New("无法停止电话服务，更新已取消")
	}
	return nil
}

// acquireManagementLockWait 等服务释放运行期共享锁后再拿独占锁。
func acquireManagementLockWait(ctx context.Context, data string) (*os.File, error) {
	deadline := time.Now().Add(25 * time.Second)
	for {
		if f, e := managementLock(data, true); e == nil {
			return f, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("电话服务未能在预期时间内停止，更新未执行")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// startServiceAfterUpdate 安装完成（并释放独占锁）后把服务拉起来；失败留给 procd/界面手动启动。
func startServiceAfterUpdate(ctx context.Context) {
	_, _ = runUpdateCommand(ctx, "/etc/init.d/DJ4G-Agent", "start")
}

// 安装只需要设备自带工具，不做固件/内核白名单；音频驱动 ABI 兼容性由已安装的
// 音频栈自行负责。
func validateUpdatePlatform(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), lookup func(string) (string, error)) error {
	arch, e := run(ctx, "uname", "-m")
	if e != nil || strings.TrimSpace(string(arch)) != "aarch64" {
		return errors.New("此安装包需要 aarch64 架构")
	}
	tools := []string{"opkg", "tar", "sha256sum"}
	if usesAPK() {
		arch, err := os.ReadFile("/etc/apk/arch")
		if err != nil || strings.TrimSpace(string(arch)) != updatePackageArch {
			return errors.New("不匹配的 APK 架构")
		}
		tools = []string{"apk", "sha256sum"}
		if q2Layout() {
			tools = append(tools, "adb", "arecord", "aplay")
			if _, e := os.Stat("/usr/lib/libasound.so.2"); e != nil {
				return errors.New("Q2 缺少 ALSA 运行库")
			}
		}
	}
	for _, tool := range tools {
		if _, e := lookup(tool); e != nil {
			return fmt.Errorf("缺少 %s，请先安装设备所需依赖", tool)
		}
	}
	return nil
}

// serviceListening 探测本机管理接口：收到任何 HTTP 响应都说明服务仍在运行；
// 连接失败说明服务已停止（可安装）。不解析响应内容，避免把不可信状态当成
// 「空闲证据」。
func serviceListening(ctx context.Context, raw string) bool {
	req, e := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if e != nil {
		return false
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, e := client.Do(req)
	if e != nil {
		return false
	}
	defer resp.Body.Close()
	return true
}

func allowedReleaseDownload(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Hostname() {
	case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	}
	return false
}
func downloadUpdate(ctx context.Context, raw, path string, limit int64) error {
	if !allowedReleaseDownload(raw) {
		return errors.New("更新下载地址无效")
	}
	client := &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || !allowedReleaseDownload(r.URL.String()) {
			return errors.New("更新下载跳转被拒绝")
		}
		return nil
	}}
	req, _ := http.NewRequestWithContext(ctx, "GET", raw, nil)
	resp, e := client.Do(req)
	if e != nil {
		return errors.New("下载失败，请检查网络后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("Release 文件不可下载或尚未发布完整")
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	n, e := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if e != nil || n > limit {
		return errors.New("下载不完整或文件超出限制")
	}
	return f.Sync()
}
func checksumFor(manifest []byte, name string) (string, error) {
	found := ""
	for _, line := range strings.Split(string(manifest), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != name {
			continue
		}
		if found != "" {
			return "", errors.New("校验清单存在重复文件")
		}
		decoded, e := hex.DecodeString(f[0])
		if e != nil || len(decoded) != 32 {
			return "", errors.New("校验和无效")
		}
		found = strings.ToLower(f[0])
	}
	if found == "" {
		return "", errors.New("Release 缺少安装包校验和")
	}
	return found, nil
}
func fileSHA(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// 校验 opkg control 元数据：包名、版本与架构必须和 Release 资产完全一致。
func validatePackageMetadata(text, tag string) error {
	values := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch key = strings.TrimSpace(key); key {
		case "Package", "Version", "Architecture":
			if values[key] != "" {
				return errors.New("安装包元数据重复")
			}
			values[key] = strings.TrimSpace(value)
		}
	}
	if values["Package"] != updatePackageName || values["Version"] != strings.TrimPrefix(tag, "v") || values["Architecture"] != updatePackageArch {
		return errors.New("安装包名称、版本或架构与目标不匹配")
	}
	return nil
}

// readPackageControl 用设备自带的 BusyBox tar 读出 ipk 内的 control：ipk 外层是
// gzip tar（debian-binary/control.tar.gz/data.tar.gz），再解一层 control.tar.gz。
// 包路径通过位置参数传给 sh，不拼接进命令字符串。
func readPackageControl(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), pkg string) ([]byte, error) {
	control, e := run(ctx, "sh", "-c", `tar -xzOf "$1" ./control.tar.gz | tar -xzO ./control`, "sh", pkg)
	if e != nil {
		return nil, errors.New("无法读取安装包元数据")
	}
	return control, nil
}

// opkg list-installed 输出形如「dj4g-agent - 0.1.1-r2」，必须精确匹配版本。
func installedVersionMatches(list, want string) bool {
	for _, line := range strings.Split(list, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[0] == updatePackageName && f[1] == "-" && f[2] == want {
			return true
		}
	}
	return false
}

func applyUpdatePackage(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), preflight func() error, report func(string, string), pkg, tag string) error {
	report("verifying", "正在验证安装包版本和设备状态")
	if strings.HasSuffix(pkg, ".apk") {
		if err := checkAPK(ctx, run, pkg, tag); err != nil {
			return err
		}
		if err := preflight(); err != nil {
			return err
		}
		report("installing", "正在安装已验证的 APK，请勿断电")
		return installAPK(ctx, run, pkg, tag)
	}
	control, e := readPackageControl(ctx, run, pkg)
	if e != nil {
		return e
	}
	if e = validatePackageMetadata(string(control), tag); e != nil {
		return e
	}
	if e = preflight(); e != nil {
		return e
	}
	report("installing", "正在安装已验证的新版本，请勿断电或关闭设备")
	if _, e = run(ctx, "opkg", "install", "--force-reinstall", pkg); e != nil {
		return errors.New("包管理器升级失败；请检查插件状态，未自动重试")
	}
	installed, e := run(ctx, "opkg", "list-installed")
	if e != nil {
		return errors.New("无法确认已安装版本，请检查插件状态")
	}
	if !installedVersionMatches(string(installed), strings.TrimPrefix(tag, "v")) {
		return errors.New("安装后的版本未确认，请检查插件状态")
	}
	return nil
}

func beginUpdate(data, tag string) (map[string]any, error) {
	if _, ok := versionParts(tag); !ok || !canOffer(tag, version) {
		return nil, errors.New("仅允许升级或用同版本发布包替换本地测试构建")
	}
	lock, e := updateFileLock(data, "update-install.lock")
	if e != nil {
		return nil, e
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if e = updatePreflight(ctx); e != nil {
		return nil, e
	}
	// Copy the running updater so opkg can replace its original executable safely.
	work, e := os.MkdirTemp("/tmp", "airsim-upgrade-")
	if e != nil {
		return nil, e
	}
	exe, e := os.Executable()
	if e != nil {
		os.RemoveAll(work)
		return nil, e
	}
	src, e := os.Open(exe)
	if e != nil {
		os.RemoveAll(work)
		return nil, e
	}
	defer src.Close()
	worker := filepath.Join(work, "worker")
	dst, e := os.OpenFile(worker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if e != nil {
		os.RemoveAll(work)
		return nil, e
	}
	_, e = io.Copy(dst, src)
	closeErr := dst.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		os.RemoveAll(work)
		return nil, e
	}
	j := updateJob{Phase: "queued", Target: tag, Message: "升级已提交，正在校验 Release", UpdatedAt: time.Now().UTC()}
	if e = updateWrite(data, "update-job.json", j); e != nil {
		os.RemoveAll(work)
		return nil, e
	}
	cmd := exec.Command(worker, "--update-worker", tag, "--data", data)
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if e = cmd.Start(); e != nil {
		os.RemoveAll(work)
		j.Phase = "failed"
		j.Message = "无法启动更新任务"
		_ = updateWrite(data, "update-job.json", j)
		return nil, e
	}
	_ = cmd.Process.Release()
	return map[string]any{"ok": true, "job": j}, nil
}

func cleanupStaleUpgradeDirs(current string) {
	dirs, _ := filepath.Glob("/tmp/airsim-upgrade-*")
	for _, dir := range dirs {
		if dir == current {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

func installUpdate(data, tag string) error {
	// FD 3 is the parent's exclusive install lock, retained until process exit.
	lock := os.NewFile(3, "update-install.lock")
	if lock == nil {
		return errors.New("更新锁缺失")
	}
	defer lock.Close()
	if e := syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return e
	}
	exe, _ := os.Executable()
	work := filepath.Dir(exe)
	if !strings.HasPrefix(work, "/tmp/airsim-upgrade-") {
		return errors.New("更新工作目录无效")
	}
	defer os.RemoveAll(work)
	cleanupStaleUpgradeDirs(work)
	set := func(phase, message string) {
		_ = updateWrite(data, "update-job.json", updateJob{Phase: phase, Target: tag, Message: message, UpdatedAt: time.Now().UTC()})
	}
	e := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if !canOffer(tag, version) {
			return errors.New("目标版本不是更新版本")
		}
		p, e := updatePolicyRead(data)
		if e != nil {
			return e
		}
		r, e := checkUpdates(ctx, p.Previews)
		if e != nil {
			return e
		}
		if r["latest"] != tag || r["status"] != "available" {
			return errors.New("Release 或更新频道已变化，请重新检查更新")
		}
		set("downloading", "正在下载并校验安装包，安装前将再次检查通话状态")
		name := releaseAssetName(tag)
		base := releasePage + "/download/" + tag + "/"
		for _, f := range []struct {
			name  string
			limit int64
		}{{"SHA256SUMS", 65536}, {"SHA256SUMS.sig", 1024}, {name, 64 << 20}} {
			if e = downloadUpdate(ctx, base+f.name, filepath.Join(work, f.name), f.limit); e != nil {
				return e
			}
		}
		manifest, e := os.ReadFile(filepath.Join(work, "SHA256SUMS"))
		if e != nil {
			return e
		}
		signature, e := os.ReadFile(filepath.Join(work, "SHA256SUMS.sig"))
		if e != nil {
			return errors.New("Release 缺少签名文件，拒绝安装")
		}
		pub, e := updateVerifyKey()
		if e != nil {
			return e
		}
		if e = verifyUpdateManifest(pub, manifest, signature); e != nil {
			return e
		}
		want, e := checksumFor(manifest, name)
		if e != nil {
			return e
		}
		got, e := fileSHA(filepath.Join(work, name))
		if e != nil || want != got {
			return errors.New("安装包 SHA-256 校验失败")
		}
		pkg := filepath.Join(work, name)
		if usesAPK() {
			if e = validateUpdatePlatform(ctx, runUpdateCommand, exec.LookPath); e != nil {
				return e
			}
			if e = prepareAPKKey(ctx, manifest, work, base); e != nil {
				return e
			}
			if e = checkAPK(ctx, runUpdateCommand, pkg, tag); e != nil {
				return e
			}
			return runAPKTransaction(ctx, data, pkg, tag, set)
		}
		// 集成版服务与更新接口同进程：先停服务释放运行期共享锁，再拿独占锁安装。
		// 工作进程已 Setsid，停服务不会终止它。
		set("verifying", "正在备份当前版本并停止电话服务")
		prev, be := backupCurrentBinary(data)
		if be != nil {
			return errors.New("无法备份当前版本，更新已取消：" + be.Error())
		}
		if e := stopServiceForUpdate(ctx); e != nil {
			return e
		}
		guard, e := acquireManagementLockWait(ctx, data)
		if e != nil {
			startServiceAfterUpdate(ctx)
			return e
		}
		applyErr := applyUpdatePackage(ctx, runUpdateCommand, func() error { return updatePreflight(ctx) }, set, pkg, tag)
		guard.Close()
		// 安装失败也必须把电话服务拉回来；若新版本装完起不来，则回滚到升级前的
		// 二进制（备份在 <data>/DJ4G-Agent.prev）。
		startServiceAfterUpdate(ctx)
		if applyErr != nil {
			if rb := restorePreviousBinary(data, prev, ctx); rb != nil {
				return fmt.Errorf("%v；自动回滚失败：%v", applyErr, rb)
			}
			return fmt.Errorf("%v（已回滚到上一版）", applyErr)
		}
		if e := waitServiceVersion(ctx, strings.TrimPrefix(tag, "v"), 25*time.Second); e != nil {
			if rb := restorePreviousBinary(data, prev, ctx); rb != nil {
				return fmt.Errorf("%v；自动回滚失败：%v", e, rb)
			}
			return fmt.Errorf("%v（已回滚到上一版）", e)
		}
		return nil
	}()
	if e != nil {
		set("failed", e.Error())
		return e
	}
	set("succeeded", "更新成功，已验证电话服务版本。请刷新页面。")
	return nil
}

func updateManagement(action, data string) any {
	var result map[string]any
	var err error
	switch action {
	case "updates-status":
		return updateStatus(data)
	case "updates-policy":
		var p updatePolicy
		d := json.NewDecoder(io.LimitReader(os.Stdin, 1024))
		d.DisallowUnknownFields()
		if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF {
			err = errors.New("更新偏好格式无效")
		} else {
			err = updateWrite(data, "update-policy.json", p)
		}
		if err == nil {
			return updateStatus(data)
		}
	case "update-install":
		var input struct {
			Tag string `json:"tag"`
		}
		d := json.NewDecoder(io.LimitReader(os.Stdin, 1024))
		d.DisallowUnknownFields()
		if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
			err = errors.New("升级请求格式无效")
		} else {
			result, err = beginUpdate(data, input.Tag)
		}
	}
	if err != nil {
		return map[string]any{"error": fmt.Sprint(err)}
	}
	return result
}

const integratedBinaryPath = "/usr/bin/DJ4G-Agent"

// backupCurrentBinary 在停服务前把当前二进制复制到 <data>/DJ4G-Agent.prev，
// 供安装/启动失败时回滚。
func backupCurrentBinary(data string) (string, error) {
	src, e := os.Open(integratedBinaryPath)
	if e != nil {
		return "", e
	}
	defer src.Close()
	dst := filepath.Join(data, "DJ4G-Agent.prev")
	tmp := dst + ".tmp"
	out, e := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0700)
	if e != nil {
		return "", e
	}
	if _, e = io.Copy(out, src); e != nil {
		out.Close()
		os.Remove(tmp)
		return "", e
	}
	if e = out.Sync(); e != nil {
		out.Close()
		os.Remove(tmp)
		return "", e
	}
	if e = out.Close(); e != nil {
		os.Remove(tmp)
		return "", e
	}
	if e = os.Rename(tmp, dst); e != nil {
		return "", e
	}
	return dst, nil
}

// restorePreviousBinary 用备份覆盖 /usr/bin 并重启服务；写临时文件再 rename，
// 避免覆盖正在执行的二进制出现 ETXTBSY。
func restorePreviousBinary(data, prev string, ctx context.Context) error {
	src, e := os.Open(prev)
	if e != nil {
		return e
	}
	defer src.Close()
	tmp := integratedBinaryPath + ".restore"
	out, e := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if e != nil {
		return e
	}
	if _, e = io.Copy(out, src); e != nil {
		out.Close()
		os.Remove(tmp)
		return e
	}
	if e = out.Sync(); e != nil {
		out.Close()
		os.Remove(tmp)
		return e
	}
	if e = out.Close(); e != nil {
		os.Remove(tmp)
		return e
	}
	if e = os.Chmod(tmp, 0755); e != nil {
		os.Remove(tmp)
		return e
	}
	if e = os.Rename(tmp, integratedBinaryPath); e != nil {
		os.Remove(tmp)
		return e
	}
	_, _ = runUpdateCommand(ctx, "/etc/init.d/DJ4G-Agent", "restart")
	return nil
}

// waitServiceVersion 等待管理接口报告目标版本，用于安装后的健康检查。
func waitServiceVersion(ctx context.Context, want string, timeout time.Duration) error {
	source := ""
	if want == version && buildSource == "local" {
		source = "github"
	}
	return waitServiceBuild(ctx, want, source, timeout)
}
func waitServiceBuild(ctx context.Context, want, source string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		req, e := http.NewRequestWithContext(ctx, "GET", serviceStatusURL, nil)
		if e == nil {
			client := &http.Client{Timeout: 3 * time.Second}
			if resp, e := client.Do(req); e == nil {
				var s struct {
					Version string `json:"version"`
					Source  string `json:"build_source"`
				}
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
				resp.Body.Close()
				if json.Unmarshal(b, &s) == nil && s.Version != "" {
					last = s.Version
					if s.Version == want && (source == "" || s.Source == source) {
						return nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if last == "" {
		return errors.New("新版本启动后管理接口不可达")
	}
	return fmt.Errorf("新版本启动后版本为 %s，期望 %s", last, want)
}
