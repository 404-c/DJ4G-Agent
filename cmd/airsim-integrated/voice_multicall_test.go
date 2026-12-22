package main

import "testing"

func TestForceEndTargetOnlyEndsTarget(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	in := &liveCall{ID: "mu300-at3-555010142-2", Index: 3, Direction: "incoming", Number: "5550101", State: "incoming"}
	out := &liveCall{ID: "mu300-at4-555010184-3", Index: 4, Direction: "outgoing", Number: "5550101", State: "dialing"}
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

func TestForceEndTargetRejectsStaleGeneration(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	in := &liveCall{ID: "mu300-at3-100-1", Index: 3, Direction: "incoming", Number: "1", State: "incoming"}
	out := &liveCall{ID: "mu300-at4-101-2", Index: 4, Direction: "outgoing", Number: "1", State: "dialing"}
	book.seen[in.id()] = in
	book.seen[out.id()] = out

	// 上一通电话迟到的挂断，不能命中同一槽位的新通话。
	book.forceEndTarget("mu300-at4-999-999")

	if _, ok := book.seen[in.id()]; !ok {
		t.Fatal("slot 3 call must remain after ending slot 4")
	}
	if _, ok := book.seen[out.id()]; !ok {
		t.Fatal("slot 4 was reused, stale ID must not end it")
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
