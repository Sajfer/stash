package server

import (
	"net/http"
	"sync"
	"time"
)

// events tells every open page that something changed. Pages then reload
// their list, so the message itself carries nothing.
type events struct {
	mu     sync.Mutex
	subs   map[chan struct{}]struct{}
	closed chan struct{}
	once   sync.Once
}

func newEvents() *events {
	return &events{subs: map[chan struct{}]struct{}{}, closed: make(chan struct{})}
}

func (e *events) close() { e.once.Do(func() { close(e.closed) }) }

func (e *events) publish() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- struct{}{}:
		default: // already has a change waiting
		}
	}
}

func (e *events) serve(w http.ResponseWriter, r *http.Request) {
	ch := make(chan struct{}, 1)
	e.mu.Lock()
	e.subs[ch] = struct{}{}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.subs, ch)
		e.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	send := func(msg string) bool {
		if _, err := w.Write([]byte(msg)); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send(": hello\n\n") {
		return
	}
	// Keeps idle connections open through proxies
	beat := time.NewTicker(25 * time.Second)
	defer beat.Stop()
	for {
		msg := ": beat\n\n"
		select {
		case <-r.Context().Done():
			return
		case <-e.closed:
			return
		case <-ch:
			msg = "data: changed\n\n"
		case <-beat.C:
		}
		if !send(msg) {
			return
		}
	}
}
