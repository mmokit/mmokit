package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/mmokit/mmokit/pkg/services/auth"
)

// handleStream — GET /admin/api/stream?topics=cells,hosts,events
//
// Single multiplexed SSE connection. The query string scopes which topics
// arrive; client demultiplexes by `event:` line.
//
// Every topic must be known (knownTopic) and granted (admin.stream.<topic>);
// otherwise the request answers 403 naming the refused topics before
// anything is subscribed. Once open, the stream ends with an
// `event: session-ended` as soon as its session leaves the store: the
// operator is deleted or changes password, the session signs out, or the
// sweeper removes it after expiry (within sessionSweepInterval).
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	rawTopics := r.URL.Query().Get("topics")
	if rawTopics == "" {
		writeJSONError(w, http.StatusBadRequest, "topics= query param required")
		return
	}
	topics := splitNonEmpty(rawTopics, ",")
	caller, _ := callerFrom(r)
	var denied []string
	for _, t := range topics {
		if !s.mayStream(caller, t) {
			denied = append(denied, t)
		}
	}
	if len(denied) > 0 {
		list := strings.Join(denied, ",")
		s.logf("stream denied user=%s topics=%s reason=unknown-or-ungranted", caller.ID, list)
		writeJSONError(w, http.StatusForbidden, "topics not permitted: "+list+
			" (each needs a known topic and its "+streamGrantPrefix+"<topic> grant)")
		return
	}
	ended := s.sessions.Ended(auth.HashToken(readSessionToken(r)))

	// The stream outlives the listener's WriteTimeout (httpserve) by design:
	// once that deadline passes every event write fails and the dashboard
	// goes silent. requireSession has already authenticated the caller, and
	// the stream still ends when the client disconnects, the session ends,
	// or the server shuts down.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		s.logf("stream user=%s: clearing the write deadline: %v; the stream ends at the server's WriteTimeout",
			caller.ID, err)
	}

	writer := newSSEWriter(w, r.Context(), topics)
	writer.writeHeaders()
	s.bus.Subscribe(writer, topics...)
	// Unsubscribe blocks until the bus dispatcher has stopped. That is required,
	// not incidental: w is only legal to write to until this handler returns, and
	// the dispatcher writes to it from another goroutine. Never make this async.
	defer s.bus.Unsubscribe(writer)

	select {
	case <-r.Context().Done():
	case <-ended:
		writer.endSession()
		s.logf("stream closed user=%s topics=%s reason=session-ended", caller.ID, strings.Join(topics, ","))
	}
}

func splitNonEmpty(s, sep string) []string {
	parts := strings.Split(s, sep)
	out := parts[:0]
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
