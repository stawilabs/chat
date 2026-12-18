package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gocloud.dev/pubsub"
	_ "gocloud.dev/pubsub/mempubsub"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	aconfig "github.com/stawilabs/chat/apps/default/config"
	"github.com/stawilabs/chat/apps/default/service/events"
	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/tests"
)

const (
	relayTestOwner  = "9bsv0s0hijjg02z5lbjg"
	relayTestPerson = "9bsv0s0hijjg02qk7l1g"
	relayTestQueue  = "mem://bot.room.relay.test"
)

type RelayOptionsSuite struct {
	tests.BaseTestSuite
}

func TestRelayOptionsSuite(t *testing.T) {
	suite.Run(t, new(RelayOptionsSuite))
}

// seen collects what the running service handled.
type seen struct {
	mu   sync.Mutex
	ids  map[string]int
	bots map[string]int
}

func (s *seen) add(m map[string]int, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m[id]++
}

func (s *seen) count(m map[string]int, id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return m[id]
}

// deliveryProbe stands in for the fan-out handler: it records every row the
// delivery relay emits.
type deliveryProbe struct{ seen *seen }

func (deliveryProbe) Name() string     { return events.RoomOutboxLoggingEventName }
func (deliveryProbe) PayloadType() any { return &eventsv1.Link{} }
func (deliveryProbe) Validate(context.Context, any) error {
	return nil
}
func (p deliveryProbe) Execute(_ context.Context, payload any) error {
	if link, ok := payload.(*eventsv1.Link); ok {
		p.seen.add(p.seen.ids, link.GetEventId())
	}
	return nil
}

// botProbe is the bot owner's end of the route.
type botProbe struct{ seen *seen }

func (p botProbe) Handle(_ context.Context, _ map[string]string, message []byte) error {
	fact := &events.RoomEventPublishedFact{}
	if err := json.Unmarshal(message, fact); err == nil {
		p.seen.add(p.seen.bots, fact.EventID)
	}
	return nil
}

var _ frevents.EventI = deliveryProbe{}

type relayRig struct {
	seen   *seen
	outbox repository.RoomOutboxRepository
	rooms  repository.RoomRepository
	evRepo repository.RoomEventRepository
}

// start runs a real Frame service whose only background consumer comes from
// outboxRelayOptions, with the given extra loops.
func (s *RelayOptionsSuite) start(
	t *testing.T, dep *definition.DependencyOption, withRoute bool, extra ...func(context.Context) error,
) (context.Context, *relayRig) {
	t.Helper()
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	ctx := t.Context()
	cfg, err := config.FromEnv[aconfig.ChatConfig]()
	require.NoError(t, err)
	cfg.DatabaseMigrate = true
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	if withRoute {
		cfg.BotRoomRoutes = relayTestOwner + "=" + relayTestQueue
	}
	ds, cleanup, err := dep.ByIsDatabase(ctx).GetRandomisedDS(ctx, dep.Prefix())
	require.NoError(t, err)
	t.Cleanup(func() { cleanup(context.Background()) })
	cfg.DatabaseMaxOpenConnections = 5
	cfg.DatabaseMaxIdleConnections = 1
	cfg.DatabasePrimaryURL = []string{ds.String()}

	ctx, svc := frame.NewServiceWithContext(ctx,
		frame.WithName("relay options"),
		frame.WithConfig(&cfg),
		frametests.WithNoopDriver(),
		frame.WithDatastore())
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	require.NoError(t, repository.Migrate(ctx, svc.DatastoreManager(), tests.MigrationPath()))

	rig := &relayRig{seen: &seen{ids: map[string]int{}, bots: map[string]int{}}}
	rig.outbox = repository.NewRoomOutboxRepository(ctx, dbPool, svc.WorkManager())
	rig.rooms = repository.NewRoomRepository(ctx, dbPool, svc.WorkManager())
	rig.evRepo = repository.NewRoomEventRepository(ctx, dbPool, svc.WorkManager())

	opts, err := outboxRelayOptions(
		ctx,
		&cfg,
		dbPool,
		svc.WorkManager(),
		svc.QueueManager(),
		svc.EventsManager(),
		extra...)
	require.NoError(t, err)
	opts = append(opts, frame.WithRegisterEvents(deliveryProbe{seen: rig.seen}))
	if withRoute {
		// A mem:// subscription needs its topic to exist; the route's own
		// publisher is only opened on first use.
		topic, topicErr := pubsub.OpenTopic(ctx, relayTestQueue)
		require.NoError(t, topicErr)
		t.Cleanup(func() { _ = topic.Shutdown(context.Background()) })
		opts = append(opts, frame.WithRegisterSubscriber(
			events.BotRoomQueueName(relayTestOwner), relayTestQueue, botProbe{seen: rig.seen}))
	}
	svc.Init(ctx, opts...)
	require.NoError(t, svc.Run(ctx, ""))
	t.Cleanup(func() {
		svc.Stop(context.Background())
		svc.DatastoreManager().Close(context.Background())
	})
	return ctx, rig
}

// message stores an event and its outbox row, as the message business does.
func (r *relayRig) message(ctx context.Context, t *testing.T, bot bool, text string) string {
	t.Helper()
	room := &models.Room{RoomType: models.RoomTypeGroup, Name: "g"}
	profile := ""
	if bot {
		room = &models.Room{
			RoomType:  models.RoomTypeBot,
			Name:      "Overdo",
			DirectKey: models.BotKey(relayTestOwner, relayTestPerson),
		}
		room.TenantID, room.PartitionID = "tenant-relay", "partition-relay"
		profile = relayTestPerson
	}
	room.GenID(ctx)
	require.NoError(t, r.rooms.Create(ctx, room))

	content, err := models.NewPayloadConverter().FromProto(&chatv1.Payload{
		Type: chatv1.PayloadType_PAYLOAD_TYPE_TEXT,
		Data: &chatv1.Payload_Text{Text: &chatv1.TextContent{Body: text}},
	})
	require.NoError(t, err)
	event := &models.RoomEvent{
		RoomID: room.GetID(), SenderID: "sub-" + util.RandomAlphaNumericString(8),
		EventType: int32(chatv1.RoomEventType_ROOM_EVENT_TYPE_EVENT), Content: content,
	}
	event.GenID(ctx)
	require.NoError(t, r.evRepo.Create(ctx, event))

	link := &eventsv1.Link{
		EventId: event.GetID(), RoomId: room.GetID(),
		Source: &eventsv1.Subscription{
			SubscriptionId: event.SenderID,
			ContactLink:    &commonv1.ContactLink{ProfileId: profile},
		},
		EventType: chatv1.RoomEventType_ROOM_EVENT_TYPE_EVENT,
		CreatedAt: timestamppb.New(time.Now()),
	}
	raw, err := protojson.Marshal(link)
	require.NoError(t, err)
	row := &models.RoomOutbox{EventID: event.GetID(), RoomID: room.GetID(), Payload: raw}
	row.GenID(ctx)
	require.NoError(t, r.outbox.Create(ctx, row))
	return event.GetID()
}

// With a bot route configured both relays run: an ordinary message is emitted
// and a bot message reaches the route. Frame keeps one background consumer, so
// registering each relay separately left only the last one running.
func (s *RelayOptionsSuite) TestOutboxRelayOptionsRunsBothRelays() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, rig := s.start(t, dep, true)
		ordinary := rig.message(ctx, t, false, "hello")
		bot := rig.message(ctx, t, true, "run 5k")

		require.Eventually(t, func() bool {
			return rig.seen.count(rig.seen.ids, ordinary) == 1 &&
				rig.seen.count(rig.seen.ids, bot) == 1 &&
				rig.seen.count(rig.seen.bots, bot) == 1
		}, 20*time.Second, 100*time.Millisecond, "ordinary emitted, bot emitted and published")
		require.Zero(t, rig.seen.count(rig.seen.bots, ordinary))
	})
}

// The Stawi reconciler shares the one background consumer with the delivery
// relay (v1.0.32 already let it replace the relay).
func (s *RelayOptionsSuite) TestStawiLoopRunsBesideDeliveryRelay() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		started := make(chan struct{})
		stopped := make(chan struct{})
		loop := func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil
		}
		ctx, rig := s.start(t, dep, false, loop)
		ordinary := rig.message(ctx, t, false, "hello")

		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("the extra loop never started")
		}
		require.Eventually(t, func() bool { return rig.seen.count(rig.seen.ids, ordinary) == 1 },
			20*time.Second, 100*time.Millisecond, "delivery relay still emits")
	})
}

func TestRunTogetherStopsAndWaitsForAll(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var exited atomic.Int32
	loop := func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		exited.Add(1)
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- runTogether(loop, loop, loop)(ctx) }()

	select {
	case <-done:
		t.Fatal("returned while the loops were still running")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	require.NoError(t, <-done)
	require.Equal(t, int32(3), exited.Load(), "every loop finished before it returned")
}

// One failing loop cancels and waits for the others and its error is returned,
// so Frame stops the service rather than running half of it.
func TestRunTogetherFailureStopsTheOthers(t *testing.T) {
	var sibling atomic.Bool
	failing := func(context.Context) error { return errors.New("relay failed") }
	running := func(ctx context.Context) error {
		<-ctx.Done()
		sibling.Store(true)
		return nil
	}
	err := runTogether(running, failing)(t.Context())
	require.EqualError(t, err, "relay failed")
	require.True(t, sibling.Load(), "the sibling was cancelled and waited for")
}
