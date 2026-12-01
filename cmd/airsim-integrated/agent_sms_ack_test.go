package main

import "testing"

// App 每次同步都会重复 ack 同一批短信；模组副本删除后必须幂等，不能再发 AT
// 或重复记日志。
func TestDropModuleCopyIsIdempotent(t *testing.T) {
	del := 0
	s := &store{msgs: map[string]*smsMessage{
		"k": {ID: 7, memory: "SM", simIndex: 3},
	}}
	deleteFn := func(string, int) error { del++; return nil }
	if !s.dropModuleCopy(7, deleteFn) {
		t.Fatal("first drop failed")
	}
	if !s.dropModuleCopy(7, deleteFn) {
		t.Fatal("second drop failed")
	}
	if !s.dropModuleCopy(7, deleteFn) {
		t.Fatal("third drop failed")
	}
	if del != 1 {
		t.Fatalf("module delete attempted %d times, want 1", del)
	}
	if s.dropModuleCopy(99, deleteFn) {
		t.Fatal("unknown id must not be reported as a module copy")
	}
}
