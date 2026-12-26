package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"
)

var (
	validID     = regexp.MustCompile(`^mu300-[A-Za-z0-9-]{1,100}$`)
	validNumber = regexp.MustCompile(`^\+?[0-9]{3,20}$`)
	validOp     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	unavailable = errors.New("unavailable")
)

type command struct {
	Action    string `json:"action"`
	Number    string `json:"number,omitempty"`
	ID        string `json:"call_id,omitempty"`
	Operation string `json:"operation_id,omitempty"`
}

func decode(b []byte) (command, bool) {
	var c command
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return c, false
	}
	return c, (c.Action == "resume" && validID.MatchString(c.ID) && c.Number == "" && validOp.MatchString(c.Operation)) ||
		(c.Action == "answer" && validID.MatchString(c.ID) && c.Number == "" && c.Operation == "") ||
		(c.Action == "dial" && c.ID == "" && validNumber.MatchString(c.Number) && validOp.MatchString(c.Operation))
}

type call struct{ ID, State, Direction string }

func (c call) ringing() bool {
	return c.Direction == "incoming" && (c.State == "incoming" || c.State == "waiting" || c.State == "ringing")
}
func (c call) matches(id, dir string) bool {
	return c.ID == id && c.Direction == dir && (c.State == "active" || dir == "outgoing" && (c.State == "dialing" || c.State == "ringing" || c.State == "alerting"))
}

type device interface {
	snapshot(context.Context) (call, error)
	free(context.Context) bool
	start(context.Context, command) (string, string)
	open(context.Context, string) (net.Conn, error)
}

type agent struct {
	api, admin, pcm string
	client          *http.Client
}

func newAgent() *agent {
	return &agent{"http://127.0.0.1:8575/api/calls/", "http://127.0.0.1:7581/status", "127.0.0.1:7580",
		&http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 3, IdleConnTimeout: 20 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (a *agent) request(ctx context.Context, uri string, payload map[string]string, dst any, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	method := "GET"
	if payload != nil {
		b, _ := json.Marshal(payload)
		reader = bytes.NewReader(b)
		method = "POST"
	}
	req, e := http.NewRequestWithContext(ctx, method, uri, reader)
	if e != nil {
		return e
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, e := a.client.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return unavailable
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 256*1024+1))
	if e != nil || len(b) > 256*1024 {
		return unavailable
	}
	return json.Unmarshal(b, dst)
}

// The compatibility list may also contain ended calls. Only use the fresh
// active identity, never a phone number, slot, old entry or the first row.
func (a *agent) snapshot(ctx context.Context) (call, error) {
	var s struct {
		Active    json.RawMessage
		Calls     []call
		Poll      *string `json:"last_poll_error"`
		Preparing bool    `json:"dial_preparing"`
	}
	if a.request(ctx, a.api+"status", nil, &s, 2500*time.Millisecond) != nil || len(s.Active) == 0 || s.Calls == nil || s.Poll == nil || *s.Poll != "" || s.Preparing {
		return call{}, unavailable
	}
	var active call
	if string(s.Active) != "null" && (json.Unmarshal(s.Active, &active) != nil || !validID.MatchString(active.ID)) {
		return call{}, unavailable
	}
	live := 0
	for _, c := range s.Calls {
		if c.State == "ended" {
			continue
		}
		live++
		if live != 1 || active.ID == "" || c != active {
			return call{}, unavailable
		}
	}
	if active.ID != "" && live != 1 {
		return call{}, unavailable
	}
	return active, nil
}
func (a *agent) free(ctx context.Context) bool {
	var s struct {
		Running   bool
		Available bool `json:"audio_available"`
		Audio     struct{ Active *bool }
		Gateway   struct {
			PCM *bool `json:"pcm_active"`
		}
		Agent struct{ Reachable bool }
		Calls struct{ Available bool }
	}
	return a.request(ctx, a.admin, nil, &s, 4*time.Second) == nil && s.Running && s.Available &&
		s.Agent.Reachable && s.Calls.Available && s.Audio.Active != nil && !*s.Audio.Active && s.Gateway.PCM != nil && !*s.Gateway.PCM
}

// /call/action intentionally omits "already_active". Check the underlying
// scoped receipt so losing an answer race to a phone cannot attach audio.
func (a *agent) start(ctx context.Context, c command) (string, string) {
	var r struct {
		Dialing, Answered, Idempotent bool
		Already                       bool   `json:"already_active"`
		ID                            string `json:"backend_id"`
		CallID                        string `json:"call_id"`
		Operation                     string `json:"operation_id"`
		Error                         string
	}
	var payload map[string]string
	switch c.Action {
	case "answer":
		if !validID.MatchString(c.ID) {
			return "", "invalid"
		}
		payload = map[string]string{"call_id": c.ID}
	case "dial":
		if !validOp.MatchString(c.Operation) || !validNumber.MatchString(c.Number) {
			return "", "invalid"
		}
		payload = map[string]string{"number": c.Number, "operation_id": "luci-web-" + c.Operation}
	default:
		return "", "invalid"
	}
	if a.request(ctx, a.api+c.Action, payload, &r, 35*time.Second) != nil || r.Error != "" {
		return "", "uncertain"
	}
	if r.Already || r.Idempotent {
		return "", "taken"
	}
	if !validID.MatchString(r.ID) || r.CallID != r.ID {
		return "", "uncertain"
	}
	if c.Action == "answer" && r.Answered && r.ID == c.ID {
		return r.ID, ""
	}
	if c.Action == "dial" && r.Dialing && r.Operation == payload["operation_id"] {
		return r.ID, ""
	}
	return "", "uncertain"
}

func (a *agent) open(ctx context.Context, id string) (net.Conn, error) {
	if !validID.MatchString(id) {
		return nil, unavailable
	}
	cn, e := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", a.pcm)
	if e != nil {
		return nil, e
	}
	stop := context.AfterFunc(ctx, func() { cn.Close() })
	defer stop()
	cn.SetDeadline(time.Now().Add(16 * time.Second))
	if _, e = io.WriteString(cn, "AIRSIMWEB1\n"+id+"\n"); e != nil {
		cn.Close()
		return nil, e
	}
	var reply [len("AIRSIMREADY")]byte
	if _, e = io.ReadFull(cn, reply[:]); e != nil || string(reply[:]) != "AIRSIMREADY" {
		cn.Close()
		return nil, unavailable
	}
	cn.SetDeadline(time.Time{})
	return cn, nil
}
