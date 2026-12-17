package business

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/stretchr/testify/require"
)

// liveStream is a client that says hello and then stays quiet until it leaves,
// as a phone with the app open does.
type liveStream struct {
	hello chan *chatv1.StreamRequest
	left  chan struct{}
	once  sync.Once

	// working closes at the second Receive, which only the worker calls.
	working  chan struct{}
	workOnce sync.Once
}

func newLiveStream() *liveStream {
	s := &liveStream{
		hello:   make(chan *chatv1.StreamRequest, 1),
		left:    make(chan struct{}),
		working: make(chan struct{}),
	}
	s.hello <- &chatv1.StreamRequest{Payload: &chatv1.StreamRequest_Hello{Hello: &chatv1.StreamHello{}}}
	return s
}

func (s *liveStream) Receive() (*chatv1.StreamRequest, error) {
	select {
	case req := <-s.hello:
		return req, nil
	default:
		s.workOnce.Do(func() { close(s.working) })
	}
	<-s.left
	return nil, io.EOF
}

func (s *liveStream) Send(*chatv1.StreamResponse) error { return nil }

func (s *liveStream) leave() { s.once.Do(func() { close(s.left) }) }

func newLifecycleManager(t *testing.T) *connectionManager {
	t.Helper()
	m, ok := NewConnectionManager(context.Background(), nil, nil, cache.NewInMemoryCache(),
		ConnectionManagerOptions{HeartbeatIntervalSec: 1}).(*connectionManager)
	require.True(t, ok)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	return m
}

// open runs a connection and returns it once set up, with its result channel.
func open(
	ctx context.Context,
	t *testing.T,
	cm *connectionManager,
	s *liveStream,
	prev Connection,
) (Connection, <-chan error) {
	t.Helper()
	t.Cleanup(s.leave)
	done := make(chan error, 1)
	go func() { done <- cm.HandleConnection(ctx, "user", "phone", s) }()
	var conn Connection
	require.Eventually(t, func() bool {
		c, ok := cm.GetConnection(ctx, "user", "phone")
		conn = c
		return ok && c != prev
	}, 2*time.Second, time.Millisecond)
	<-s.working
	return conn, done
}

func ended(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		require.Fail(t, "the stream stayed open with nothing delivering to it")
		return nil
	}
}

func TestStaleConnectionEndsItsStream(t *testing.T) {
	cm := newLifecycleManager(t)
	conn, done := open(t.Context(), t, cm, newLiveStream(), nil)

	conn.Lock()
	conn.Metadata().LastHeartbeat = time.Now().Add(-time.Hour).Unix()
	conn.Unlock()
	cm.performCleanup(t.Context())

	require.ErrorIs(t, ended(t, done), ErrConnectionClosed)
	require.Zero(t, cm.connPool.size())
}

func TestReconnectEndsTheOldStreamAndKeepsTheNew(t *testing.T) {
	cm := newLifecycleManager(t)
	first, firstDone := open(t.Context(), t, cm, newLiveStream(), nil)
	second, secondDone := open(t.Context(), t, cm, newLiveStream(), first)

	require.ErrorIs(t, ended(t, firstDone), ErrConnectionClosed)

	held, ok := cm.GetConnection(t.Context(), "user", "phone")
	require.True(t, ok, "the old stream's teardown removed the new connection")
	require.Same(t, second, held)
	_, found, err := cm.GetConnectionMetadata(t.Context(), "user", "phone")
	require.NoError(t, err)
	require.True(t, found, "the old stream's teardown marked the device offline")
	select {
	case err = <-secondDone:
		require.Fail(t, "the new stream ended", "%v", err)
	default:
	}
}

func TestClientLeavingClearsItsMetadata(t *testing.T) {
	cm := newLifecycleManager(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, done := open(ctx, t, cm, newLiveStream(), nil)

	cancel()
	require.ErrorIs(t, ended(t, done), context.Canceled)
	_, found, err := cm.GetConnectionMetadata(t.Context(), "user", "phone")
	require.NoError(t, err)
	require.False(t, found, "a device that left still looks online")
}

func TestShutdownEndsAQuietStream(t *testing.T) {
	cm := newLifecycleManager(t)
	_, done := open(t.Context(), t, cm, newLiveStream(), nil)
	require.NoError(t, cm.Shutdown(t.Context()))
	require.ErrorIs(t, ended(t, done), ErrShuttingDown)
}

func TestDrainClosesEveryStreamPromptly(t *testing.T) {
	cm := newLifecycleManager(t)
	_, done := open(t.Context(), t, cm, newLiveStream(), nil)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	cm.DrainConnections(ctx)

	require.Less(t, time.Since(start), 5*time.Second, "drain waited for clients instead of closing them")
	require.ErrorIs(t, ended(t, done), ErrConnectionClosed)
	require.Zero(t, cm.connPool.size())
}
