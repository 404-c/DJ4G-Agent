package main

import (
	"net/http"
	"sort"
	"strconv"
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
	if len(visible) == 0 || webRevision(visible) != revision {
		return 0, false
	}
	if err := savePrivateJSON(s.path, keep); err != nil {
		if err == errSMSCommitUncertain {
			s.failed = true
		}
		return 0, false
	}
	s.msgs = keep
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
	mux.HandleFunc("GET /maintenance/sms/list", func(w http.ResponseWriter, r *http.Request) {
		const size = 20
		messages := s.list()
		pages := max(1, (len(messages)+size-1)/size)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = min(pages, max(1, page))
		out := make([]map[string]any, 0, size)
		for i := len(messages) - 1 - (page-1)*size; i >= 0 && len(out) < size; i-- {
			m := messages[i]
			preview := []rune(m.Content)
			if len(preview) > 28 {
				preview = append(preview[:28], '…')
			}
			peer, dir := m.Sender, "mi"
			if m.Type == 2 {
				peer, dir = m.Recipient, "mo"
			}
			if peer == "" {
				peer = m.Peer
			}
			out = append(out, map[string]any{"id": m.webID(), "peer": peer, "time": m.Timestamp, "dir": dir, "status": "read", "preview": string(preview)})
		}
		vWriteJSON(w, 200, map[string]any{"msgs": out, "revision": webRevision(messages), "total": len(messages), "page": page, "pages": pages, "unread": 0})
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
		vWriteJSON(w, 200, map[string]any{"ok": true, "text": "message\n---\n" + m.Content})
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
