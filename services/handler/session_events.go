package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	StatusPending     = "pending"
	StatusCreating    = "creating"
	StatusRegistering = "registering"
	StatusReady       = "ready"
	StatusFailed      = "failed"
)

type sessionEvent struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Port   *int   `json:"port,omitempty"`
}

func (e sessionEvent) terminal() bool {
	return e.Status == StatusReady || e.Status == StatusFailed
}

type sessionBroker struct {
	mu   sync.Mutex
	subs map[string]map[chan sessionEvent]struct{}
}

func newSessionBroker() *sessionBroker {
	return &sessionBroker{subs: map[string]map[chan sessionEvent]struct{}{}}
}

func (b *sessionBroker) Subscribe(id string) (chan sessionEvent, func()) {
	ch := make(chan sessionEvent, 8)
	b.mu.Lock()
	if b.subs[id] == nil {
		b.subs[id] = map[chan sessionEvent]struct{}{}
	}
	b.subs[id][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs[id], ch)
		if len(b.subs[id]) == 0 {
			delete(b.subs, id)
		}
		b.mu.Unlock()
	}
}

func (b *sessionBroker) Publish(id string, ev sessionEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[id] {
		select {
		case ch <- ev:
		default:
		}
	}
}

var sessionEvents = newSessionBroker()

func SessionEvents(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		workspaceID := r.PathValue("id")
		sessionID := r.PathValue("session_id")
		userID, _ := UserIDFromContext(r.Context())

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}

		ch, unsub := sessionEvents.Subscribe(sessionID)
		defer unsub()

		var status string
		var errMsg sql.NullString
		var port sql.NullInt32
		err := db.QueryRowContext(r.Context(),
			`SELECT s.status, s.error, s.gateway_port FROM sessions s
			 JOIN workspaces w ON w.id = s.workspace_id
			 WHERE s.id = $1 AND w.id = $2 AND w.user_id = $3`,
			sessionID, workspaceID, userID,
		).Scan(&status, &errMsg, &port)
		if err == sql.ErrNoRows {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("failed to look up session: %v", err), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		initial := sessionEvent{Status: status, Error: errMsg.String}
		if port.Valid {
			p := int(port.Int32)
			initial.Port = &p
		}
		writeSSEEvent(w, flusher, initial)
		if initial.terminal() {
			return
		}

		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case ev := <-ch:
				writeSSEEvent(w, flusher, ev)
				if ev.terminal() {
					return
				}
			case <-ticker.C:
				fmt.Fprint(w, ": heartbeat\n\n")
				flusher.Flush()
			}
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, ev sessionEvent) {
	b, _ := json.Marshal(ev)
	fmt.Fprintf(w, "data: %s\n\n", b)
	flusher.Flush()
}
