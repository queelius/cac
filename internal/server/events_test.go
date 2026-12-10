package server

import (
	"sync/atomic"
	"testing"
	"time"
)

func recv(t *testing.T, ch <-chan snapshotMsg) snapshotMsg {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for snapshot")
		return snapshotMsg{}
	}
}

func TestEventHubSharesOnePollAndDedupes(t *testing.T) {
	var polls atomic.Int32
	var sig atomic.Value
	sig.Store("v1")
	h := newEventHub(func() snapshotMsg {
		polls.Add(1)
		s := sig.Load().(string)
		return snapshotMsg{payload: "payload-" + s, sig: s}
	}, time.Hour) // only kicks drive polls in this test

	if h.running() {
		t.Fatal("hub should not run without subscribers")
	}
	a, unsubA := h.subscribe()
	b, unsubB := h.subscribe()
	if !h.running() {
		t.Fatal("hub should run with subscribers")
	}

	h.kick()
	if m := recv(t, a); m.payload != "payload-v1" {
		t.Fatalf("a got %q", m.payload)
	}
	if m := recv(t, b); m.payload != "payload-v1" {
		t.Fatalf("b got %q", m.payload)
	}
	if n := polls.Load(); n != 1 {
		t.Fatalf("expected 1 shared poll for 2 subscribers, got %d", n)
	}

	// Same signature: polled, but nothing is pushed.
	h.kick()
	deadline := time.Now().Add(2 * time.Second)
	for polls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case m := <-a:
		t.Fatalf("unchanged snapshot should not be pushed, got %q", m.payload)
	case <-time.After(50 * time.Millisecond):
	}

	sig.Store("v2")
	h.kick()
	if m := recv(t, a); m.sig != "v2" {
		t.Fatalf("expected v2, got %q", m.sig)
	}

	unsubA()
	unsubA() // idempotent
	if !h.running() {
		t.Fatal("hub should keep running while b is subscribed")
	}
	unsubB()
	if h.running() {
		t.Fatal("hub should stop after last unsubscribe")
	}
}

func TestEventHubSlowSubscriberGetsLatestOnly(t *testing.T) {
	h := newEventHub(func() snapshotMsg { return snapshotMsg{} }, time.Hour)
	ch, unsub := h.subscribe()
	defer unsub()
	for _, s := range []string{"1", "2", "3"} {
		h.publish(snapshotMsg{payload: "p" + s, sig: s})
	}
	if m := recv(t, ch); m.sig != "3" {
		t.Fatalf("slow subscriber should see latest snapshot, got %q", m.sig)
	}
	select {
	case m := <-ch:
		t.Fatalf("expected no backlog, got %q", m.sig)
	default:
	}
	h.publish(snapshotMsg{}) // empty payloads are ignored
	select {
	case m := <-ch:
		t.Fatalf("empty payload should not be published, got %+v", m)
	default:
	}
}
