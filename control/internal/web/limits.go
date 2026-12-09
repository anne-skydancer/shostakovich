// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"net/http"
	"strings"
	"time"
)

// Request size and time limits applied to every route by Handler.
const (
	// MaxJSONBodyBytes bounds ordinary API request bodies.
	MaxJSONBodyBytes int64 = 1 << 20
	// MaxImportBodyBytes bounds the import dry-run upload.
	MaxImportBodyBytes int64 = 16 << 20
	// DefaultMaxUploadBytes bounds one media upload request (a whole album).
	DefaultMaxUploadBytes int64 = 4 << 30

	// requestReadTimeout is how long a client may take to send an ordinary
	// request body; uploadReadTimeout allows for large albums on slow links.
	requestReadTimeout = 60 * time.Second
	uploadReadTimeout  = 2 * time.Hour
)

// limitRequests wraps next with a per-route body size cap and read deadline.
// The WebDJ WebSocket is exempt from the deadline: it is a long-lived
// connection that the handler hijacks.
func (s *Server) limitRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		limit, timeout := MaxJSONBodyBytes, requestReadTimeout
		switch {
		case strings.HasPrefix(path, "/api/v1/stations/") && strings.HasSuffix(path, "/webdj"):
			timeout = 0
		case strings.HasPrefix(path, "/api/v1/stations/") && strings.HasSuffix(path, "/files/upload"):
			limit, timeout = s.maxUploadBytes, uploadReadTimeout
		case path == "/api/v1/ops/import-dry-run":
			limit = MaxImportBodyBytes
		}
		if r.Body != nil && r.Body != http.NoBody {
			if r.ContentLength > limit {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		if timeout > 0 {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout))
		}
		next.ServeHTTP(w, r)
	})
}

// SetMaxUploadBytes changes the per-request media upload limit (default 4 GiB).
func (s *Server) SetMaxUploadBytes(n int64) {
	if n > 0 {
		s.maxUploadBytes = n
	}
}
