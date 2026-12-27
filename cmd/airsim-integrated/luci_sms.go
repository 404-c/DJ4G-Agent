package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
)

// Use a stable ID for detail and delete. List position can change while a
// confirmation dialog is open, or when the phone acknowledges another SMS.
func (m *smsMessage) webID() string { return smsDigest("web", m.key, m.ID)[:32] }

func (s *store) webMessage(id string) *smsMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.msgs {
		if m.webID() == id {
			return m
		}
	}
	return nil
}

// A browser confirmation covers all visible pages, including any pages
// the user is not on. Compare the same ID set under the store lock when
// clearing. Never remove an SMS received after the browser rendered.
func webRevision(messages []*smsMessage) string {
	ids := make([]string, 0, len(messages))
	for _, m := range messages {
		ids = append(ids, m.webID())
	}
	sort.Strings(ids)
	return smsDigest("web-list", ids)[:32]
}

func (s *store) clearWeb(revision string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || len(revision) != 32 {
		return 0, false
	}
	keep := make(map[string]*smsMessage)
	visible := make([]*smsMessage, 0, len(s.msgs))
	for key, m := range s.msgs {
		if m.total > 1 {
			keep[key] = m
			continue
		}
		visible = append(visible, m)
	}
	if len(visible) == 0 || webRevision(visible) != revision || s.preserveCursorLocked() != nil {
		return 0, false
	}
	if err := savePrivateJSON(s.path, keep); err != nil {
		if err == errSMSCommitUncertain {
			s.failed = true
		}
		return 0, false
	}
	s.msgs = keep
	s.revision++
	return len(visible), true
}

func registerWebSMS(mux *http.ServeMux, s *store) {
	mux.HandleFunc("GET /maintenance/sms/job", func(w http.ResponseWriter, r *http.Request) {
		idle := smsSubmitMu.TryLock()
		if idle {
			smsSubmitMu.Unlock()
		}
		vWriteJSON(w, 200, map[string]bool{"none": idle, "running": !idle})
	})
	mux.HandleFunc("GET /maintenance/sms/list", s.listWeb)
	mux.HandleFunc("POST /maintenance/sms/filter", s.listWeb)
	mux.HandleFunc("POST /maintenance/sms/read/{id}", func(w http.ResponseWriter, r *http.Request) {
		m := s.webMessage(r.PathValue("id"))
		ok := m != nil && (!m.Unread || s.updateSMS(m, func(n *smsMessage) { n.Unread = false }))
		vWriteJSON(w, 200, map[string]bool{"ok": ok})
	})
	mux.HandleFunc("POST /maintenance/sms/privacy", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Notice *bool `json:"notice"`
		}
		if s.pushDir == "" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 256)).Decode(&in) != nil || in.Notice == nil {
			http.Error(w, "invalid", 400)
			return
		}
		cloudagent.SMSPolicyMu.Lock()
		defer cloudagent.SMSPolicyMu.Unlock()
		ok := savePrivateJSON(filepath.Join(s.pushDir, "sms-notice.json"), *in.Notice) == nil
		vWriteJSON(w, 200, map[string]bool{"ok": ok})
	})
	mux.HandleFunc("POST /maintenance/sms/clear/{revision}", func(w http.ResponseWriter, r *http.Request) {
		n, ok := s.clearWeb(r.PathValue("revision"))
		if !ok {
			vWriteJSON(w, 409, map[string]any{"error": "短信列表已变化或保存失败，请刷新核对"})
			return
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "deleted": n})
	})
	mux.HandleFunc("GET /maintenance/sms/show/{id}", func(w http.ResponseWriter, r *http.Request) {
		m := s.webMessage(r.PathValue("id"))
		if m == nil {
			http.NotFound(w, r)
			return
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "unread": m.Unread, "text": "message\n---\n" + m.Content})
	})
	mux.HandleFunc("POST /maintenance/sms/delete/{id}", func(w http.ResponseWriter, r *http.Request) {
		m := s.webMessage(r.PathValue("id"))
		if m == nil || !s.deleteByID(m.ID) {
			vWriteJSON(w, 409, map[string]any{"error": "短信已变化或存储失败"})
			return
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "deleted": 1})
	})
}

func (s *store) listWeb(w http.ResponseWriter, r *http.Request) {
	const size = 20
	var filter struct {
		Page, Query, Peer, Line string
		Unread, Threads         bool
	}
	if r.Method == "POST" {
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&filter) != nil || len(filter.Query) > 512 || len(filter.Peer) > 256 || len(filter.Line) > 64 {
			http.Error(w, "invalid", 400)
			return
		}
	} else {
		filter.Page = r.URL.Query().Get("page")
	}
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	msgs := s.list()
	type row struct {
		M             *smsMessage
		Peer          string
		Count, Unread int
	}
	rows := []row{}
	type threadKey struct{ peer, account string }
	peers := map[threadKey]int{}
	current := lineSnapshot(currentOwner())
	unread, pending, failed := 0, 0, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Unread {
			unread++
		}
		if m.Push != nil {
			switch m.Push.State {
			case "pending":
				pending++
			case "accepted", "history":
			default:
				failed++
			}
		}
		peer := m.smsPeer()
		line := m.line().Account
		if line == "" {
			line = "unbound"
		}
		if filter.Line != "" && filter.Line != line {
			continue
		}
		key := threadKey{peer, line}
		if filter.Peer != "" && filter.Peer != peer || filter.Unread && !m.Unread || q != "" && !strings.Contains(strings.ToLower(peer), q) && !strings.Contains(strings.ToLower(m.Content), q) {
			continue
		}
		idx, found := peers[key]
		if !found || !filter.Threads {
			idx = len(rows)
			peers[key] = idx
			rows = append(rows, row{M: m, Peer: peer})
		}
		rows[idx].Count++
		if m.Unread {
			rows[idx].Unread++
		}
	}
	pages := max(1, (len(rows)+size-1)/size)
	page, _ := strconv.Atoi(filter.Page)
	page = min(pages, max(1, page))
	out := make([]map[string]any, 0, size)
	for _, x := range rows[(page-1)*size : min(len(rows), page*size)] {
		m := x.M
		preview := []rune(m.Content)
		if len(preview) > 28 {
			preview = append(preview[:28], '…')
		}
		dir, status := "mi", "read"
		if m.Type == 2 {
			dir = "mo"
		}
		if m.Unread {
			status = "unread"
		}
		line := m.line()
		account := line.Account
		if account == "" {
			account = "unbound"
		}
		receipt := ""
		attempts := 0
		var nextMS, lastMS int64
		notification := ""
		if m.Push != nil {
			notification = m.Push.State
			receipt, attempts, lastMS = m.Push.Receipt, m.Push.Attempts, m.Push.LastAttempt
			if notification == "pending" && m.Push.Next < time.UnixMilli(m.Push.Received).Add(24*time.Hour).UnixMilli() {
				nextMS = m.Push.Next
			}
		}
		out = append(out, map[string]any{
			"line": account, "carrier": line.Carrier,
			"receipt": receipt, "attempts": attempts, "next_ms": nextMS, "last_ms": lastMS,
			"id": m.webID(), "peer": x.Peer, "time": m.Timestamp, "dir": dir, "status": status, "preview": string(preview), "count": x.Count, "unread": x.Unread, "notification": notification, "cleanup": m.Slots.summary(), "synced": len(m.Ack) > 0})
	}
	revision := ""
	if q == "" && filter.Line == "" && filter.Peer == "" && !filter.Unread && !filter.Threads {
		revision = webRevision(msgs)
	}
	mode, issue := "off", ""
	if d, err := readDestination(s.pushDir); err == nil {
		mode = d.policy.Mode
		if d.notice {
			mode = "notice"
		}
	} else if code, ok := err.(notificationIssue); ok {
		issue = string(code)
	}
	vWriteJSON(w, 200, map[string]any{"current_line": current.Account, "msgs": out, "revision": revision, "total": len(rows), "page": page, "pages": pages, "unread": unread, "mode": mode, "issue": issue, "pending": pending, "failed": failed})
}
