package queues

import (
	"context"
	"errors"
	"time"

	"buf.build/gen/go/antinvestor/device/connectrpc/go/v2/device/v1/devicev1connect"
	devicev1 "buf.build/gen/go/antinvestor/device/protocolbuffers/go/device/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/util"

	"github.com/stawilabs/chat/apps/default/config"
	"github.com/stawilabs/chat/pkg/resilience"
)

// breakingDeviceClient guards the device service calls on the delivery path
// (Search and Notify) with a circuit breaker. Every other method passes
// straight through to the wrapped client.
type breakingDeviceClient struct {
	devicev1connect.DeviceServiceClient

	breaker *resilience.CircuitBreaker
}

// NewBreakingDeviceClient wraps cli so that Search and Notify fail fast with
// resilience.ErrCircuitOpen while the device service is unavailable.
func NewBreakingDeviceClient(
	ctx context.Context,
	cli devicev1connect.DeviceServiceClient,
	cfg *config.ChatConfig,
) devicev1connect.DeviceServiceClient {
	log := util.Log(ctx)
	breaker := resilience.NewCircuitBreaker(resilience.Settings{
		Name:                "device-service",
		MaxFailures:         int64(cfg.DeviceCBMaxFailures),
		ResetTimeout:        time.Duration(cfg.DeviceCBResetTimeoutSeconds) * time.Second,
		HalfOpenMaxRequests: int64(cfg.DeviceCBHalfOpenMaxRequests),
		IsFailure:           isDependencyFailure,
		OnStateChange: func(name string, from, to resilience.State) {
			log.WithField("circuit_breaker", name).
				WithField("from", from.String()).
				WithField("to", to.String()).
				Warn("circuit breaker state changed")
		},
	})
	return &breakingDeviceClient{DeviceServiceClient: cli, breaker: breaker}
}

func (c *breakingDeviceClient) Search(
	ctx context.Context,
	req *devicev1.SearchRequest,
) (devicev1connect.DeviceServiceSearchClientStream, error) {
	var stream devicev1connect.DeviceServiceSearchClientStream
	err := c.breaker.Execute(func() error {
		var callErr error
		stream, callErr = c.DeviceServiceClient.Search(ctx, req)
		return callErr
	})
	return stream, err
}

func (c *breakingDeviceClient) Notify(
	ctx context.Context,
	req *devicev1.NotifyRequest,
) (*devicev1.NotifyResponse, error) {
	var resp *devicev1.NotifyResponse
	err := c.breaker.Execute(func() error {
		var callErr error
		resp, callErr = c.DeviceServiceClient.Notify(ctx, req)
		return callErr
	})
	return resp, err
}

// isDependencyFailure reports whether err says the device service is unhealthy.
// A caller that gave up, or a request the service refused on its merits, says
// nothing about the service's health and must not open the circuit.
func isDependencyFailure(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		return true
	}
	switch connectErr.Code() { //nolint:exhaustive // only availability codes count
	case connect.CodeUnavailable,
		connect.CodeDeadlineExceeded,
		connect.CodeResourceExhausted,
		connect.CodeInternal,
		connect.CodeUnknown:
		return true
	default:
		return false
	}
}
