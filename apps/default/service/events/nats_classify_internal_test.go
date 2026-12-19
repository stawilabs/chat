package events

import (
	"strings"
	"testing"

	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
)

// Against a real NATS server whose max_payload is below the message, the error
// the real driver returns is recognised as being about the message, and a
// route that cannot be reached is not.
func TestNatsRefusalIsClassifiedAgainstTheRealDriver(t *testing.T) {
	ctx := t.Context()
	container, err := tcnats.Run(ctx, "nats:latest",
		tcnats.WithUsername("u"), tcnats.WithPassword("p"),
		tcnats.WithConfigFile(strings.NewReader("max_payload: 2048\n")))
	require.NoError(t, err)
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(container) })
	uri, err := container.ConnectionString(ctx)
	require.NoError(t, err)
	host := strings.TrimPrefix(uri, "nats://")

	_, svc := frame.NewServiceWithContext(ctx, frame.WithName("nats classify"), frametests.WithNoopDriver())
	qm := svc.QueueManager()
	require.NoError(t, qm.AddPublisher(ctx, "bot.test", "nats://u:p@"+host+"/bot.test"))
	pub, err := qm.GetPublisher("bot.test")
	require.NoError(t, err)
	require.NoError(t, pub.Init(ctx))

	require.NoError(t, pub.Publish(ctx, map[string]string{"x": "small"}))

	err = pub.Publish(ctx, map[string]string{"x": strings.Repeat("a", 16*1024)})
	require.Error(t, err)
	t.Logf("driver error for an oversized message: %v", err)
	require.True(t, aboutTheMessage(err), "the oversized message is the row's own failure: %v", err)

	require.NoError(t, qm.AddPublisher(ctx, "bot.dead", "nats://u:p@127.0.0.1:1/bot.dead"))
	dead, err := qm.GetPublisher("bot.dead")
	require.NoError(t, err)
	err = dead.Init(ctx)
	require.Error(t, err)
	require.False(t, aboutTheMessage(err), "an unreachable route is the route's: %v", err)
}
