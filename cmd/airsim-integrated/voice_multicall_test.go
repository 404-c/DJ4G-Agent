package main

import "testing"

func TestCallIDIndex(t *testing.T) {
	cases := []struct {
		id   string
		idx  int
		want bool
	}{
		{"mu300-at3-1797402569742-2", 3, true},
		{"mu300-at12-1797402570284-9", 12, true},
		{"mu300-at4", 4, true},
		{"mu300-at0-1-1", 0, false},
		{"local:abc:1:uuid", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := callIDIndex(c.id)
		if ok != c.want || (ok && got != c.idx) {
			t.Fatalf("callIDIndex(%q) = %d,%v; want %d,%v", c.id, got, ok, c.idx, c.want)
		}
	}
}

func TestForceEndTargetOnlyEndsTarget(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	in := &liveCall{ID: "mu300-at3-1797402569742-2", Index: 3, Direction: "incoming", Number: "10000000003", State: "incoming"}
	out := &liveCall{ID: "mu300-at4-1797402570284-3", Index: 4, Direction: "outgoing", Number: "10000000003", State: "dialing"}
	book.seen[in.id()] = in
	book.seen[out.id()] = out

	book.forceEndTarget(out.ID)

	if len(book.seen) != 1 {
		t.Fatalf("seen after forceEndTarget = %d, want 1", len(book.seen))
	}
	if _, ok := book.seen[in.id()]; !ok {
		t.Fatal("incoming call must remain live when outgoing call is hung up")
	}
	if _, ok := book.seen[out.id()]; ok {
		t.Fatal("targeted call must be removed")
	}
	ended := 0
	for _, h := range book.history {
		if h.ID == out.ID && h.State == "ended" {
			ended++
		}
		if h.ID == in.ID {
			t.Fatal("non-target call must not be written as ended")
		}
	}
	if ended != 1 {
		t.Fatalf("ended history for target = %d, want 1", ended)
	}
}

func TestForceEndTargetIndexOnlyMatch(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	in := &liveCall{ID: "mu300-at3-100-1", Index: 3, Direction: "incoming", Number: "1", State: "incoming"}
	out := &liveCall{ID: "mu300-at4-101-2", Index: 4, Direction: "outgoing", Number: "1", State: "dialing"}
	book.seen[in.id()] = in
	book.seen[out.id()] = out

	// App 手里的 id 可能与 book 里的不完全一致（旧槽位/旧序号），按槽位号仍能定向结束。
	book.forceEndTarget("mu300-at4-999-999")

	if _, ok := book.seen[in.id()]; !ok {
		t.Fatal("slot 3 call must remain after ending slot 4")
	}
	if _, ok := book.seen[out.id()]; ok {
		t.Fatal("slot 4 call must be ended by index match")
	}
}

func TestSnapshotActivePrefersConnectedCall(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	in := &liveCall{ID: "mu300-at3-1-1", Index: 3, Direction: "incoming", Number: "1", State: "ringing"}
	out := &liveCall{ID: "mu300-at4-2-2", Index: 4, Direction: "outgoing", Number: "1", State: "active"}
	book.seen[in.id()] = in
	book.seen[out.id()] = out

	history, live, _ := book.snapshot()
	if len(live) != 2 {
		t.Fatalf("live = %d, want 2", len(live))
	}
	if len(history) == 0 || history[0].ID != out.ID || history[0].State != "active" {
		t.Fatalf("snapshot active = %+v, want connected outgoing call first", history)
	}
}
