package queues_test

import (
	"context"
	"testing"

	"buf.build/gen/go/antinvestor/device/connectrpc/go/v2/device/v1/devicev1connect"
	devicev1 "buf.build/gen/go/antinvestor/device/protocolbuffers/go/device/v1"
	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"

	"github.com/stawilabs/chat/apps/default/config"
	"github.com/stawilabs/chat/apps/default/service/queues"
	"github.com/stawilabs/chat/pkg/resilience"
)

// notifyCounter is a device client whose Notify fails with a fixed error.
type notifyCounter struct {
	devicev1connect.DeviceServiceClient

	err   error
	calls int
}

func (n *notifyCounter) Notify(context.Context, *devicev1.NotifyRequest) (*devicev1.NotifyResponse, error) {
	n.calls++
	return nil, n.err
}

func breakerConfig() *config.ChatConfig {
	return &config.ChatConfig{
		DeviceCBMaxFailures:         3,
		DeviceCBResetTimeoutSeconds: 3600,
		DeviceCBHalfOpenMaxRequests: 1,
	}
}

func TestBreakingDeviceClient_OpensOnUnavailableAndFailsFast(t *testing.T) {
	ctx := context.Background()
	inner := &notifyCounter{err: connect.NewError(connect.CodeUnavailable, "device service down")}
	cli := queues.NewBreakingDeviceClient(ctx, inner, breakerConfig())

	for range 3 {
		_, err := cli.Notify(ctx, &devicev1.NotifyRequest{})
		require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	}

	_, err := cli.Notify(ctx, &devicev1.NotifyRequest{})
	require.ErrorIs(t, err, resilience.ErrCircuitOpen)
	require.Equal(t, 3, inner.calls, "an open circuit must not reach the device service")
}

func TestBreakingDeviceClient_RefusalsDoNotOpenTheCircuit(t *testing.T) {
	ctx := context.Background()
	inner := &notifyCounter{err: connect.NewError(connect.CodeNotFound, "no such device")}
	cli := queues.NewBreakingDeviceClient(ctx, inner, breakerConfig())

	for range 10 {
		_, err := cli.Notify(ctx, &devicev1.NotifyRequest{})
		require.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	}
	require.Equal(t, 10, inner.calls)
}
