// Package httpserve holds the request policy every mmokit HTTP listener
// shares: the connection timeouts each one sets, the client IP behind trusted
// proxies (ClientIP, --trusted-proxies), the one browser-origin allowlist
// (Origins, --allowed-origins) and the CSRF check on cookie-authenticated
// state-changing requests (Origins.CheckCrossOrigin).
// internal/archtest.TestEveryHTTPServerHasTimeouts fails for any http.Server
// in the module that does not set all four timeouts.
//
// A handler whose response legitimately outlives WriteTimeout (a Server-Sent
// Events stream, a WebSocket upgrade) lifts it for its own response with
// http.NewResponseController(w).SetWriteDeadline(time.Time{}) once the caller
// is authorized to stream. It need not touch the read deadline: net/http
// clears that itself once the request body is consumed (HTTP/1.1) and arms
// HTTP/2's per-stream read timer only for a request body.
package httpserve

import "time"

// Server timeouts. Each one bounds a way a client can hold a connection, and
// with it a goroutine and a file descriptor, while doing nothing useful.
const (
	// ReadHeaderTimeout bounds the request line and headers: the slowloris
	// defence. Ten seconds is far beyond any honest client's first packet.
	ReadHeaderTimeout = 10 * time.Second

	// ReadTimeout bounds the whole request, body included. Request bodies are
	// capped at 1 MiB (admin commands) or less, so 30 s still admits a client
	// on a ~35 KB/s link.
	ReadTimeout = 30 * time.Second

	// WriteTimeout bounds producing and sending the response, measured from
	// the end of the request headers. It must exceed the slowest handler's
	// own budget or a slow answer is cut off mid-write: admin command
	// invocation waits up to 30 s for the dispatcher (pkg/admin
	// handleCommandInvoke), so this is double that.
	WriteTimeout = 60 * time.Second

	// IdleTimeout bounds a kept-alive connection between requests (and an
	// HTTP/2 connection with no open stream).
	IdleTimeout = 120 * time.Second
)
