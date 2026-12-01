package server

import (
	"testing"
	"time"
)

func TestSSEHubPublish(t *testing.T) {
	h := newSSEHub()
	a, b := h.subscribe(), h.subscribe()

	h.publish([]byte("x"))
	for i, ch := range []chan []byte{a, b} {
		select {
		case got := <-ch:
			if string(got) != "x" {
				t.Fatalf("client %d got %q, want %q", i, got, "x")
			}
		default:
			t.Fatalf("client %d received nothing", i)
		}
	}

	h.unsubscribe(a)
	h.publish([]byte("y"))
	select {
	case got := <-a:
		t.Fatalf("unsubscribed client still received %q", got)
	default:
	}
	select {
	case got := <-b:
		if string(got) != "y" {
			t.Fatalf("client b got %q, want %q", got, "y")
		}
	case <-time.After(time.Second):
		t.Fatal("client b missed the message")
	}

	// 缓冲已满时应直接丢弃，不能阻塞抓取。
	done := make(chan struct{})
	go func() {
		h.publish([]byte("z"))
		h.publish([]byte("w"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("publish blocked on a slow client")
	}
}
