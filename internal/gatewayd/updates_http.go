package gatewayd

// 更新检查/安装的本机管理接口（127.0.0.1:7581）。
// 只给 rpcd 转发用，不注册到 LAN 控制端口；安装会先停服务再交给 detached worker。

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

func (d *daemon) registerUpdateRoutes(mux *http.ServeMux) {
	data := d.dataDir
	mux.HandleFunc("/updates/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			write(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
			return
		}
		write(w, http.StatusOK, updateStatus(data))
	})
	mux.HandleFunc("/updates/check", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			write(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
			return
		}
		var input struct {
			Previews *bool `json:"previews"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
		dec.DisallowUnknownFields()
		previews := true
		if e := dec.Decode(&input); e != nil && !errors.Is(e, io.EOF) {
			write(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "更新检查请求格式无效"})
			return
		}
		if input.Previews != nil {
			previews = *input.Previews
		}
		result, e := checkUpdatesCached(r.Context(), data, previews, true)
		if e != nil {
			write(w, http.StatusBadGateway, map[string]any{"ok": false, "error": e.Error()})
			return
		}
		write(w, http.StatusOK, result)
	})
	mux.HandleFunc("/updates/policy", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			write(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
			return
		}
		var policy updatePolicy
		dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
		dec.DisallowUnknownFields()
		if e := dec.Decode(&policy); e != nil || dec.Decode(new(any)) != io.EOF {
			write(w, http.StatusBadRequest, map[string]any{"error": "更新偏好格式无效"})
			return
		}
		if e := updateWrite(data, "update-policy.json", policy); e != nil {
			write(w, http.StatusInternalServerError, map[string]any{"error": "无法保存更新偏好"})
			return
		}
		write(w, http.StatusOK, updateStatus(data))
	})
	mux.HandleFunc("/updates/install", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			write(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
			return
		}
		var input struct {
			Tag string `json:"tag"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
		dec.DisallowUnknownFields()
		if e := dec.Decode(&input); e != nil || dec.Decode(new(any)) != io.EOF {
			write(w, http.StatusBadRequest, map[string]any{"error": "升级请求格式无效"})
			return
		}
		result, e := beginUpdate(data, input.Tag)
		if e != nil {
			write(w, http.StatusBadRequest, map[string]any{"error": e.Error()})
			return
		}
		write(w, http.StatusOK, result)
	})
}
