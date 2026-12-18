package connectserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/pitabwire/util"
)

const (
	// envelopeBytes is Connect's per-message prefix: one flag byte and a
	// four-byte length.
	envelopeBytes = 5

	streamContentType = "application/connect+proto"
)

// Socket serves Connect streaming procedures over a WebSocket, beside plain
// HTTP.
//
// A bidirectional stream needs the request body to reach the server while the
// response is open. Cloudflare holds an HTTP request until its body ends, so
// the app's stream can never start through the public edge; a WebSocket passes
// both ways. Socket carries the same bytes: each side's Connect stream is cut
// into binary messages at arbitrary points and joined again, and next runs the
// procedure exactly as it would over HTTP/2.
//
// A request that is not a WebSocket handshake goes to next untouched.
// authorize runs before the handshake is accepted, so a client with an expired
// token gets a 401 it can act on; next still authenticates the call itself.
func Socket(
	next http.Handler, limits Limits, authorize func(*http.Request) error, opts ...SocketOption,
) http.Handler {
	var options socketOptions
	for _, opt := range opts {
		opt(&options)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			next.ServeHTTP(w, r)
			return
		}
		if err := authorize(r); err != nil {
			util.Log(r.Context()).WithError(err).Debug("socket handshake refused")
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			// Accept has already answered the client.
			util.Log(r.Context()).WithError(err).Debug("socket handshake failed")
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(int64(limits.ReadMaxBytes) + envelopeBytes)

		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		out := &socketWriter{ctx: ctx, conn: conn, header: http.Header{}}
		next.ServeHTTP(out, streamRequest(ctx, r, &socketReader{ctx: ctx, conn: conn, gone: cancel}))
		out.Flush()

		if out.status != 0 && out.status != http.StatusOK {
			_ = conn.Close(websocket.StatusPolicyViolation, http.StatusText(out.status))
			return
		}
		if options.goingAway() {
			_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
			return
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
	})
}

// SocketOption configures Socket.
type SocketOption func(*socketOptions)

type socketOptions struct {
	draining <-chan struct{}
}

// WithGoingAway closes sockets with 1001 Going Away, rather than a normal
// closure, once draining is closed: the client should reconnect, to another
// instance, at once.
func WithGoingAway(draining <-chan struct{}) SocketOption {
	return func(o *socketOptions) { o.draining = draining }
}

func (o socketOptions) goingAway() bool {
	if o.draining == nil {
		return false
	}
	select {
	case <-o.draining:
		return true
	default:
		return false
	}
}

// streamRequest is the HTTP/2 Connect request the socket stands for.
func streamRequest(ctx context.Context, r *http.Request, body io.ReadCloser) *http.Request {
	req := r.Clone(ctx)
	req.Method = http.MethodPost
	// Full duplex is what Connect checks the protocol version for, and the
	// socket provides it.
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
	req.Body = body
	req.ContentLength = -1
	for _, name := range []string{
		"Connection", "Upgrade",
		"Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol",
		// The reply's headers, which would name its compression, do not cross
		// the socket.
		"Connect-Accept-Encoding", "Accept-Encoding",
	} {
		req.Header.Del(name)
	}
	req.Header.Set("Content-Type", streamContentType)
	req.Header.Set("Connect-Protocol-Version", "1")
	return req
}

// socketReader joins the client's binary messages into the request body.
type socketReader struct {
	ctx  context.Context
	conn *websocket.Conn
	// gone ends the call once the client has left: a hijacked request's
	// context does not follow its connection.
	gone context.CancelFunc
	rest []byte
}

func (s *socketReader) Read(p []byte) (int, error) {
	for len(s.rest) == 0 {
		kind, msg, err := s.conn.Read(s.ctx)
		if err != nil {
			s.gone()
			if code := websocket.CloseStatus(err); code == websocket.StatusNormalClosure ||
				code == websocket.StatusGoingAway {
				return 0, io.EOF
			}
			if errors.Is(err, io.EOF) {
				// The connection dropped; that is not the end of the stream.
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if kind != websocket.MessageBinary {
			s.gone()
			return 0, errors.New("socket: text message on a binary stream")
		}
		s.rest = msg
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func (s *socketReader) Close() error { return nil }

// socketWriter sends what the handler writes between two flushes as one binary
// message. Connect flushes after every stream message.
type socketWriter struct {
	ctx    context.Context
	conn   *websocket.Conn
	header http.Header
	status int
	buf    bytes.Buffer
	err    error
}

func (s *socketWriter) Header() http.Header { return s.header }

func (s *socketWriter) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
}

func (s *socketWriter) Write(p []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	if s.err != nil {
		return 0, s.err
	}
	return s.buf.Write(p)
}

func (s *socketWriter) Flush() {
	// An error page is not part of the stream; the close code reports it.
	if s.err != nil || s.status > http.StatusOK || s.buf.Len() == 0 {
		return
	}
	s.err = s.conn.Write(s.ctx, websocket.MessageBinary, s.buf.Bytes())
	s.buf.Reset()
}
