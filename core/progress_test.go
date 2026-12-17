package core

import (
	"sync"
	"testing"
	"time"
)

func newTestProgressEditor() (*progressEditor, func() []string) {
	var mu sync.Mutex
	var sent []string
	pe := &progressEditor{
		edit: func(text string) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, text)
			return nil
		},
	}
	return pe, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, sent...)
	}
}

func TestProgressEditorCoalescesInsteadOfDropping(t *testing.T) {
	pe, sent := newTestProgressEditor()

	pe.set("1 of 32")
	// Inside the throttle window: these must not be sent, but the newest one must
	// not be lost either.
	pe.set("2 of 32")
	pe.set("3 of 32")

	if got := sent(); len(got) != 1 || got[0] != "1 of 32" {
		t.Fatalf("expected only the first update to be sent, got %v", got)
	}

	// Window closed: the next update carries the newest text, and the skipped
	// intermediate values are simply superseded rather than leaving a stale count.
	pe.mu.Lock()
	pe.lastSent = time.Now().Add(-progressEditInterval - time.Second)
	pe.mu.Unlock()
	pe.set("4 of 32")

	got := sent()
	if len(got) != 2 || got[1] != "4 of 32" {
		t.Fatalf("expected the newest text to be sent once the window opened, got %v", got)
	}
}

func TestProgressEditorSkipsIdenticalText(t *testing.T) {
	pe, sent := newTestProgressEditor()

	pe.set("same")
	pe.setNow("same")

	if got := sent(); len(got) != 1 {
		t.Fatalf("identical text should not be re-sent, got %v", got)
	}
}

func TestProgressEditorSetNowBypassesThrottle(t *testing.T) {
	pe, sent := newTestProgressEditor()

	pe.set("31 of 32")
	pe.setNow("32 of 32")

	got := sent()
	if len(got) != 2 || got[1] != "32 of 32" {
		t.Fatalf("terminal update must bypass the throttle, got %v", got)
	}
}

func TestProgressEditorRetriesAfterFailedEdit(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	fail := true
	pe := &progressEditor{
		edit: func(text string) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, text)
			if fail {
				return errTestEditFailed
			}
			return nil
		},
	}

	pe.setNow("1 of 32")
	mu.Lock()
	fail = false
	mu.Unlock()
	// A failed edit left the old text on screen, so the same text must be sendable.
	pe.setNow("1 of 32")

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("expected the failed edit to be retried, got %v", sent)
	}
}

var errTestEditFailed = errTestEdit{}

type errTestEdit struct{}

func (errTestEdit) Error() string { return "edit failed" }

func TestProgressEditorAsyncDoesNotBlockAndCoalesces(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondDone := make(chan struct{})

	var mu sync.Mutex
	var sent []string
	callNum := 0
	pe := &progressEditor{
		async:    true,
		interval: 20 * time.Millisecond,
		edit: func(text string) error {
			mu.Lock()
			callNum++
			n := callNum
			mu.Unlock()
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
			}
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			if n == 2 {
				close(secondDone)
			}
			return nil
		},
	}
	defer pe.close()

	start := time.Now()
	pe.set("51 of 120")
	<-firstStarted
	pe.set("52 of 120")
	pe.set("53 of 120")
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("async set() blocked caller for %s", elapsed)
	}

	close(releaseFirst)
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for coalesced async progress flush")
	}

	pe.setNow("Success! /start")
	pe.close()

	mu.Lock()
	defer mu.Unlock()
	want := []string{"51 of 120", "53 of 120", "Success! /start"}
	if len(sent) != len(want) {
		t.Fatalf("sent = %v, want %v", sent, want)
	}
	for i := range want {
		if sent[i] != want[i] {
			t.Fatalf("sent[%d] = %q, want %q (all: %v)", i, sent[i], want[i], sent)
		}
	}
}

func TestProgressEditorAsyncSetNowLandsLastAfterInFlightEdit(t *testing.T) {
	inFlight := make(chan struct{})
	release := make(chan struct{})

	var mu sync.Mutex
	var sent []string
	pe := &progressEditor{
		async:    true,
		interval: 10 * time.Millisecond,
		edit: func(text string) error {
			if text == "working" {
				close(inFlight)
				<-release
			}
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			return nil
		},
	}
	defer pe.close()

	pe.set("working")
	<-inFlight

	done := make(chan struct{})
	go func() {
		pe.setNow("Success! /start")
		close(done)
	}()

	time.Sleep(15 * time.Millisecond)
	close(release)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("setNow did not complete after in-flight edit finished")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || sent[0] != "working" || sent[1] != "Success! /start" {
		t.Fatalf("sent = %v, want [working Success! /start]", sent)
	}
}

func TestProgressEditorAsyncCloseStopsPendingWait(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	firstDone := make(chan struct{})
	pe := &progressEditor{
		async:    true,
		interval: 10 * time.Second,
		edit: func(text string) error {
			mu.Lock()
			sent = append(sent, text)
			mu.Unlock()
			if text == "first" {
				close(firstDone)
			}
			return nil
		},
	}

	pe.set("first")
	<-firstDone
	pe.set("pending-within-window")

	closeDone := make(chan struct{})
	go func() {
		pe.close()
		close(closeDone)
	}()

	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("close() blocked on throttle timer instead of stopping promptly")
	}
}
