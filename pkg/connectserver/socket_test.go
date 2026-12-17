package connectserver_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"buf.build/gen/go/stawi/chat/connectrpc/go/v2/chat/v1/chatv1connect"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"connectrpc.com/connect/v2"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/stawilabs/chat/pkg/connectserver"
)

// echoGateway answers each request with a message carrying the client's
// resume token, until the client leaves or asks it to fail.
type echoGateway struct {
	chatv1connect.UnimplementedGatewayServiceHandler

	ended chan error
}

func (g *echoGateway) Stream(_ context.Context, s chatv1connect.GatewayServiceStreamServerStream) error {
	err := g.run(s)
	g.ended <- err
	return err
}

func (g *echoGateway) run(s chatv1connect.GatewayServiceStreamServerStream) error {
	for {
		req, err := s.Receive()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		token := req.GetHello().GetResumeToken()
		if token == "fail" {
			return connect.NewError(connect.CodeResourceExhausted, "too many devices")
		}
		if err = s.Send(&chatv1.StreamResponse{Id: token}); err != nil {
			return err
		}
	}
}

func serveSocket(
	t *testing.T, authorize func(*http.Request) error, opts ...connectserver.SocketOption,
) (string, *echoGateway) {
	t.Helper()
	g := &echoGateway{ended: make(chan error, 1)}
	server := connect.NewServer(connectserver.ErrorInterceptor())
	chatv1connect.RegisterGatewayServiceHandler(server, g)
	mux := http.NewServeMux()
	connectserver.Mount(mux, server, connectserver.Gateway())
	srv := httptest.NewServer(connectserver.Socket(mux, connectserver.Gateway(), authorize, opts...))
	t.Cleanup(srv.Close)
	return srv.URL, g
}

func allow(*http.Request) error { return nil }

func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.Dial(t.Context(),
		strings.Replace(url, "http", "ws", 1)+chatv1connect.GatewayServiceStreamProcedure, nil)
	require.NoError(t, err)
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	conn.SetReadLimit(1 << 24)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func hello(t *testing.T, token string) []byte {
	t.Helper()
	msg, err := proto.Marshal(&chatv1.StreamRequest{
		Payload: &chatv1.StreamRequest_Hello{Hello: &chatv1.StreamHello{ResumeToken: token}},
	})
	require.NoError(t, err)
	out := make([]byte, 5, 5+len(msg))
	binary.BigEndian.PutUint32(out[1:], uint32(len(msg)))
	return append(out, msg...)
}

// reply reads one whole message and splits off its Connect prefix.
func reply(t *testing.T, conn *websocket.Conn) (byte, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	kind, msg, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageBinary, kind)
	require.GreaterOrEqual(t, len(msg), 5)
	require.Len(t, msg[5:], int(binary.BigEndian.Uint32(msg[1:5])))
	return msg[0], msg[5:]
}

func TestSocketCarriesBothDirectionsAtOnce(t *testing.T) {
	url, g := serveSocket(t, allow)
	conn := dial(t, url)

	// Each answer arrives while the client can still send: the property plain
	// HTTP loses behind the public edge.
	for _, token := range []string{"one", "two", strings.Repeat("long", 100_000)} {
		require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, hello(t, token)))
		flags, body := reply(t, conn)
		require.Zero(t, flags, "a compressed reply, with nothing to tell the client so")
		got := &chatv1.StreamResponse{}
		require.NoError(t, proto.Unmarshal(body, got))
		require.Equal(t, token, got.GetId())
	}

	require.NoError(t, conn.Close(websocket.StatusNormalClosure, ""))
	require.NoError(t, <-g.ended, "a client that left is an error")
}

func TestSocketJoinsASplitMessage(t *testing.T) {
	url, _ := serveSocket(t, allow)
	conn := dial(t, url)
	msg := hello(t, "split")
	require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, msg[:3]))
	require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, msg[3:]))
	_, body := reply(t, conn)
	require.Contains(t, string(body), "split")
}

func TestSocketReportsTheHandlersError(t *testing.T) {
	url, _ := serveSocket(t, allow)
	conn := dial(t, url)
	require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, hello(t, "fail")))
	flags, body := reply(t, conn)
	require.Equal(t, byte(2), flags, "not an end-of-stream message")
	require.Contains(t, string(body), "resource_exhausted")
	require.Contains(t, string(body), "too many devices")
	_, _, err := conn.Read(t.Context())
	require.Equal(t, websocket.StatusNormalClosure, websocket.CloseStatus(err))
}

func TestSocketDroppedClientEndsTheCall(t *testing.T) {
	url, g := serveSocket(t, allow)
	conn := dial(t, url)
	require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, hello(t, "one")))
	_, _ = reply(t, conn)
	require.NoError(t, conn.CloseNow())
	select {
	case err := <-g.ended:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		require.Fail(t, "the call outlived its client")
	}
}

func TestSocketRefusesBeforeTheHandshake(t *testing.T) {
	url, _ := serveSocket(t, func(*http.Request) error { return errors.New("expired") })
	_, resp, err := websocket.Dial(t.Context(),
		strings.Replace(url, "http", "ws", 1)+chatv1connect.GatewayServiceStreamProcedure, nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestSocketLeavesPlainRequestsAlone(t *testing.T) {
	url, _ := serveSocket(t, func(*http.Request) error { return errors.New("not consulted") })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		url+chatv1connect.GatewayServiceStreamProcedure, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusHTTPVersionNotSupported, resp.StatusCode, "Connect's own answer over HTTP/1.1")
}

func TestSocketSaysGoingAwayWhileDraining(t *testing.T) {
	draining := make(chan struct{})
	url, _ := serveSocket(t, allow, connectserver.WithGoingAway(draining))
	close(draining)
	conn := dial(t, url)
	require.NoError(t, conn.Write(t.Context(), websocket.MessageBinary, hello(t, "fail")))
	_, _ = reply(t, conn)
	_, _, err := conn.Read(t.Context())
	require.Equal(t, websocket.StatusGoingAway, websocket.CloseStatus(err))
}
