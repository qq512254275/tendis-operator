package redisclient

import (
	"context"
	"errors"
	"testing"
)

func TestFakeFactoryBasicCalls(t *testing.T) {
	state := NewFakeState()
	factory := NewFakeFactory(state)

	c := factory("10.0.0.1:6379", "")
	defer c.Close()

	if err := c.ClusterMeet(context.Background(), "10.0.0.2", "6379"); err != nil {
		t.Fatalf("MEET: %v", err)
	}
	if err := c.ClusterAddSlots(context.Background(), 0, 1, 2); err != nil {
		t.Fatalf("ADDSLOTS: %v", err)
	}
	if err := c.ClusterReplicate(context.Background(), "nid"); err != nil {
		t.Fatalf("REPLICATE: %v", err)
	}

	calls := state.CallsFor("10.0.0.1:6379")
	if len(calls) != 3 {
		t.Fatalf("calls count = %d, want 3", len(calls))
	}
	if calls[0].Cmd != "MEET" || calls[0].Args[0] != "10.0.0.2" || calls[0].Args[1] != "6379" {
		t.Errorf("MEET call wrong: %+v", calls[0])
	}
	if calls[1].Cmd != "ADDSLOTS" || len(calls[1].Args) != 3 {
		t.Errorf("ADDSLOTS call wrong: %+v", calls[1])
	}
	if calls[2].Cmd != "REPLICATE" || calls[2].Args[0] != "nid" {
		t.Errorf("REPLICATE call wrong: %+v", calls[2])
	}
}

func TestFakeMyIDDefaultAndOverride(t *testing.T) {
	state := NewFakeState()
	state.NodeID["10.0.0.1:6379"] = "custom-id"
	factory := NewFakeFactory(state)

	id, err := factory("10.0.0.1:6379", "").ClusterMyID(context.Background())
	if err != nil || id != "custom-id" {
		t.Errorf("override id = %q err=%v", id, err)
	}
	// 未注入时使用 addr 兜底
	id2, err := factory("10.0.0.9:6379", "").ClusterMyID(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if id2 != "node-10.0.0.9:6379" {
		t.Errorf("fallback id = %q", id2)
	}
}

func TestFakeFailInjection(t *testing.T) {
	state := NewFakeState()
	state.FailMeet["a"] = errors.New("meet fail")
	state.FailAddSlots["b"] = errors.New("slots fail")
	state.FailMyID["c"] = errors.New("myid fail")
	state.FailReplicate["d"] = errors.New("repl fail")

	factory := NewFakeFactory(state)

	if err := factory("a", "").ClusterMeet(context.Background(), "h", "p"); err == nil {
		t.Error("expected meet fail")
	}
	if err := factory("b", "").ClusterAddSlots(context.Background(), 1); err == nil {
		t.Error("expected slots fail")
	}
	if _, err := factory("c", "").ClusterMyID(context.Background()); err == nil {
		t.Error("expected myid fail")
	}
	if err := factory("d", "").ClusterReplicate(context.Background(), "x"); err == nil {
		t.Error("expected replicate fail")
	}
}

func TestInt32ToString(t *testing.T) {
	cases := map[int32]string{
		0:           "0",
		1:           "1",
		16383:       "16383",
		-5:          "-5",
		-2147483648: "-2147483648",
	}
	for in, want := range cases {
		if got := int32ToString(in); got != want {
			t.Errorf("int32ToString(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultFactoryTypeCheck(t *testing.T) {
	// 仅检查能构造出非 nil 并实现接口；不会真的连接。
	c := DefaultFactory("127.0.0.1:65530", "")
	if c == nil {
		t.Fatal("DefaultFactory returned nil")
	}
	_ = c.Close()
}
