package main

import "testing"

func TestCallBookSnapshotIncludesDialing(t *testing.T) {
	book := &callBook{}
	book.update([]liveCall{{Index: 3, Number: "10086", Direction: "outgoing", State: "dialing"}})
	history, _, _ := book.snapshot()
	if len(history) != 1 || history[0].State != "dialing" || history[0].ID != "mu300-at3" {
		t.Fatalf("dialing call missing from snapshot: %+v", history)
	}
}
