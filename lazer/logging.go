package lazer

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"
)

type requestIDKey struct{}

func newRequestID() string {
	var id [8]byte
	if _, err := rand.Read(id[:]); err == nil {
		return hex.EncodeToString(id[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

func requestID(r *http.Request) string {
	if id, ok := r.Context().Value(requestIDKey{}).(string); ok {
		return id
	}
	return newRequestID()
}

func logField(value string, limit int) string {
	if len(value) > limit {
		return value[:limit] + "..."
	}
	return value
}

func requestPeer(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return logField(r.RemoteAddr, 128)
}

// LogRequests deliberately logs URL.Path only: query strings, headers, request
// bodies and response bodies can contain passwords or tokens.
func LogRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
		w.Header().Set("X-Request-ID", id)
		begin := time.Now()
		sni := ""
		if r.TLS != nil {
			sni = r.TLS.ServerName
		}
		log.Printf("http.begin request_id=%s method=%q host=%q path=%q peer=%q tls=%t sni=%q", id, r.Method, logField(r.Host, 255), logField(r.URL.Path, 512), requestPeer(r), r.TLS != nil, logField(sni, 255))
		response := &loggedResponse{ResponseWriter: w}
		defer func() {
			status := response.status
			if status == 0 {
				status = http.StatusOK
			}
			log.Printf("http.end request_id=%s method=%q path=%q status=%d duration_ms=%d", id, r.Method, logField(r.URL.Path, 512), status, time.Since(begin).Milliseconds())
		}()
		next.ServeHTTP(response, r)
	})
}

type loggedResponse struct {
	http.ResponseWriter
	status int
}

func (w *loggedResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *loggedResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
func (w *loggedResponse) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
func (w *loggedResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("HTTP transport does not support WebSocket upgrade")
	}
	conn, buffer, err := hijacker.Hijack()
	if err == nil {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, buffer, err
}

type authLog struct {
	server                                            *Server
	request                                           *http.Request
	id                                                string
	begin                                             time.Time
	grant, clientID, username, source, result, reason string
	userID                                            int64
	status                                            int
}

func (s *Server) beginAuth(w http.ResponseWriter, r *http.Request) *authLog {
	id := requestID(r)
	w.Header().Set("X-Request-ID", id)
	return &authLog{server: s, request: r, id: id, begin: time.Now(), result: "error", reason: "internal_error", status: 503}
}
func (a *authLog) finish() {
	a.server.logger.Printf("lazer.auth request_id=%s method=%q host=%q path=%q peer=%q grant=%q client_id=%q username=%q user_id=%d source=%q result=%q reason=%q status=%d duration_ms=%d",
		a.id, a.request.Method, logField(a.request.Host, 255), logField(a.request.URL.Path, 512), requestPeer(a.request), logField(a.grant, 32), logField(a.clientID, 32), logField(a.username, 64), a.userID, a.source, a.result, a.reason, a.status, time.Since(a.begin).Milliseconds())
}
func (a *authLog) set(status int, result, reason string) {
	a.status, a.result, a.reason = status, result, reason
}
