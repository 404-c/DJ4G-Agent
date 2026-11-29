// 录音下载服务：只在 LAN 地址上监听，路径必须带启动时生成的随机 token，
// 因此公网（WAN 只放行 9543-9545/8443 等）访问不到，也不需要再开端口。
package main

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"os"
	"path"
	"strings"
)

const (
	recordingsAddr  = "192.168.31.1:8790"
	recordingsToken = "/opt/airsim/data/recordings.token"
	recordingsRoot  = "/opt/airsim/recordings"
)

func recordingToken() string {
	if b, err := os.ReadFile(recordingsToken); err == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 16 {
			return t
		}
	}
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	t := hex.EncodeToString(buf)
	_ = os.WriteFile(recordingsToken+".tmp", []byte(t), 0o600)
	_ = os.Rename(recordingsToken+".tmp", recordingsToken)
	return t
}

func runRecordingsServer() {
	token := recordingToken()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		rel := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(r.URL.Path)), "/")
		if rel == "" || strings.Contains(rel, "..") || !strings.HasSuffix(rel, ".wav") {
			http.NotFound(w, r)
			return
		}
		base := path.Base(rel)
		if !strings.HasPrefix(base, "cloud-") && !strings.HasPrefix(base, "call-") {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(recordingsRoot + "/" + rel)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if fi, err := f.Stat(); err == nil {
			w.Header().Set("Content-Type", "audio/wav")
			w.Header().Set("Content-Length", itoa(fi.Size()))
		}
		_, _ = ioCopy(w, f)
	})
	log.Printf("recordings: serving %s on %s (token protected)", recordingsRoot, recordingsAddr)
	if err := http.ListenAndServe(recordingsAddr, mux); err != nil {
		log.Printf("recordings server stopped: %v", err)
	}
}
