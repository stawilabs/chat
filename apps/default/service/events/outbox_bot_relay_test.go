package events_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/stawilabs/chat/apps/default/service/events"
	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/tests"
)

type BotRelayTestSuite struct {
	tests.BaseTestSuite
}

func TestBotRelayTestSuite(t *testing.T) {
	suite.Run(t, new(BotRelayTestSuite))
}

// scriptedRoute is a bot queue whose behaviour a test controls.
type scriptedRoute struct {
	mu      sync.Mutex
	mode    string // "ok", "fail" or "block"
	release chan struct{}
	calls   int
	got     []string
}

func newScriptedRoute(mode string) *scriptedRoute {
	return &scriptedRoute{mode: mode, release: make(chan struct{})}
}

func (r *scriptedRoute) setMode(mode string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = mode
}

func (r *scriptedRoute) published() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.got...)
}

func (r *scriptedRoute) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *scriptedRoute) Initiated() bool              { return true }
func (r *scriptedRoute) Ref() string                  { return "bot.room." + botOwner }
func (r *scriptedRoute) Init(_ context.Context) error { return nil }
func (r *scriptedRoute) Stop(_ context.Context) error { return nil }
func (r *scriptedRoute) As(_ any) bool                { return false }

func (r *scriptedRoute) Publish(_ context.Context, payload any, _ ...map[string]string) error {
	r.mu.Lock()
	r.calls++
	mode := r.mode
	r.mu.Unlock()
	switch mode {
	case "fail":
		return errors.New("route refused the message")
	case "block":
		// Ignores its context, like a driver stuck in a network call.
		<-r.release
		return errors.New("released")
	}
	fact, ok := payload.(*events.RoomEventPublishedFact)
	if !ok {
		return errors.New("unexpected payload")
	}
	r.mu.Lock()
	r.got = append(r.got, fact.EventID)
	r.mu.Unlock()
	return nil
}

// routeManager opens the bot route lazily, like the real queue manager does.
type routeManager struct {
	stubQueueManager
	route  *scriptedRoute
	addErr atomic.Value // error
	adds   atomic.Int32
	opened atomic.Bool
}

func (m *routeManager) AddPublisher(_ context.Context, _ string, _ string) error {
	m.adds.Add(1)
	if failure, _ := m.addErr.Load().(*failedOpenError); failure != nil {
		return failure.error
	}
	m.opened.Store(true)
	return nil
}

func (m *routeManager) failOpens(err error) { m.addErr.Store(&failedOpenError{err}) }

type failedOpenError struct{ error }

func (m *routeManager) GetPublisher(name string) (queue.Publisher, error) {
	if name == events.BotRoomQueueName(botOwner) {
		if !m.opened.Load() {
			return nil, errors.New("publisher not found")
		}
		return m.route, nil
	}
	return m.publisher, nil
}

type botRig struct {
	delivery *events.OutboxRelay
	bot      *events.OutboxRelay
	emitter  *lockedCountingEmitter
	h        *factHarness
	dbPool   pool.Pool
	route    *scriptedRoute
	qm       *routeManager
}

func (s *BotRelayTestSuite) newRig(ctx context.Context, svc *frame.Service, route *scriptedRoute, opened bool) *botRig {
	workMan := svc.WorkManager()
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
	eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
	outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

	qm := &routeManager{stubQueueManager: stubQueueManager{publisher: &recordingPublisher{}}, route: route}
	qm.opened.Store(opened)
	fp := events.NewRoomEventFactPublisher(roomRepo, eventRepo, qm, factQueueName,
		map[string]string{botOwner: "nats://user:secret@bot.example/room"})
	emitter := &lockedCountingEmitter{Manager: svc.EventsManager(), emitted: map[string]int{}}
	delivery := events.NewOutboxRelay(outboxRepo, emitter, fp)
	return &botRig{
		delivery: delivery,
		bot:      delivery.BotRelay(),
		emitter:  emitter,
		h:        &factHarness{roomRepo: roomRepo, eventRepo: eventRepo, outbox: outboxRepo},
		dbPool:   dbPool,
		route:    route,
		qm:       qm,
	}
}

// dueAgain makes every undispatched row claimable now and waits out the
// in-memory route cooldown, as if the backoff had passed.
func (g *botRig) dueAgain(ctx context.Context, t *testing.T) {
	t.Helper()
	time.Sleep(1100 * time.Millisecond)
	require.NoError(t, g.dbPool.DB(ctx, false).Table("room_outbox").
		Where("dispatched = ?", false).Update("next_attempt_at", 0).Error)
}

func (g *botRig) row(ctx context.Context, t *testing.T, eventID string) *models.RoomOutbox {
	t.Helper()
	row := &models.RoomOutbox{}
	require.NoError(t, g.dbPool.DB(ctx, false).Where("event_id = ?", eventID).First(row).Error)
	return row
}

func (g *botRig) botMessage(ctx context.Context, t *testing.T, room, text string) string {
	t.Helper()
	return g.h.seedEventFrom(ctx, t, room, botPerson, textPayload(text))
}

func (g *botRig) ordinary(ctx context.Context, t *testing.T, n int) []string {
	t.Helper()
	room := g.h.seedRoom(ctx, t, data.JSONMap{})
	ids := make([]string, 0, n)
	for range n {
		ids = append(ids, g.h.seedEvent(ctx, t, room, votePayload("m", "yes")))
	}
	return ids
}

// A route that blocks must not hold ordinary messages: they are fanned out and
// dispatched at once, the bot message is only handed over.
func (s *BotRelayTestSuite) TestBlockedRouteDoesNotDelayOrdinaryMessages() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		route := newScriptedRoute("block")
		t.Cleanup(func() { close(route.release) })
		g := s.newRig(ctx, svc, route, true)

		botRoom := g.h.seedBotRoom(ctx, t, botOwner, botPerson)
		botEvent := g.botMessage(ctx, t, botRoom, "first")
		ordinary := g.ordinary(ctx, t, 3)

		started := time.Now()
		require.NoError(t, g.delivery.Drain(ctx))
		require.Less(t, time.Since(started), 500*time.Millisecond, "delivery never waits on a bot route")
		require.Zero(t, route.callCount(), "the delivery relay does not touch the route")
		for _, id := range ordinary {
			require.True(t, g.row(ctx, t, id).Dispatched)
			require.Equal(t, 1, g.emitter.count(id))
		}
		handed := g.row(ctx, t, botEvent)
		require.True(t, handed.Emitted)
		require.False(t, handed.Dispatched)
		require.Zero(t, handed.Attempts)
		require.Equal(t, 1, g.emitter.count(botEvent))

		started = time.Now()
		require.NoError(t, g.bot.Drain(ctx))
		require.Less(t, time.Since(started), 5*time.Second, "a blocked publish is cut off")
		held := g.row(ctx, t, botEvent)
		require.False(t, held.Dispatched)
		require.Zero(t, held.Attempts, "a route that does not answer costs the row no attempt")
		require.Greater(t, held.NextAttemptAt, time.Now().UnixMilli())

		// The delivery relay never takes a handed-over row again.
		require.NoError(t, g.delivery.Drain(ctx))
		require.Equal(t, 1, g.emitter.count(botEvent), "no bot failure re-fans-out a message")

		route.setMode("ok")
		g.dueAgain(ctx, t)
		require.NoError(t, g.bot.Drain(ctx))
		require.True(t, g.row(ctx, t, botEvent).Dispatched)
		require.Equal(t, []string{botEvent}, route.published())
	})
}

// A route that fails at once is tried once per pass, not once per row.
func (s *BotRelayTestSuite) TestFailingRouteIsTriedOncePerPass() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		route := newScriptedRoute("fail")
		g := s.newRig(ctx, svc, route, true)

		botRoom := g.h.seedBotRoom(ctx, t, botOwner, botPerson)
		botIDs := []string{
			g.botMessage(ctx, t, botRoom, "1"),
			g.botMessage(ctx, t, botRoom, "2"),
			g.botMessage(ctx, t, botRoom, "3"),
		}
		ordinary := g.ordinary(ctx, t, 2)

		require.NoError(t, g.delivery.Drain(ctx))
		require.NoError(t, g.bot.Drain(ctx))

		require.Equal(t, 1, route.callCount())
		for _, id := range botIDs {
			row := g.row(ctx, t, id)
			require.False(t, row.Dispatched)
			require.Zero(t, row.Attempts)
		}
		for _, id := range ordinary {
			require.True(t, g.row(ctx, t, id).Dispatched)
		}
	})
}

// A route that is down for far more passes than a row has attempts loses
// nothing: once it is back every message is delivered once, in order.
func (s *BotRelayTestSuite) TestRouteDownForManyPassesThenBack() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		route := newScriptedRoute("fail")
		g := s.newRig(ctx, svc, route, true)

		botRoom := g.h.seedBotRoom(ctx, t, botOwner, botPerson)
		first := g.botMessage(ctx, t, botRoom, "1")
		second := g.botMessage(ctx, t, botRoom, "2")

		for range events.MaxOutboxAttempts * 2 {
			require.NoError(t, g.delivery.Drain(ctx))
			require.NoError(t, g.bot.Drain(ctx))
			require.NoError(t, g.dbPool.DB(ctx, false).Table("room_outbox").
				Where("dispatched = ?", false).Update("next_attempt_at", 0).Error)
		}
		for _, id := range []string{first, second} {
			row := g.row(ctx, t, id)
			require.False(t, row.Dispatched, "never given up on while the route is down")
			require.Zero(t, row.Attempts)
		}

		route.setMode("ok")
		g.dueAgain(ctx, t)
		require.NoError(t, g.delivery.Drain(ctx))
		require.NoError(t, g.bot.Drain(ctx))

		require.Equal(t, []string{first, second}, route.published())
		require.Equal(t, 1, g.emitter.count(first))
		require.Equal(t, 1, g.emitter.count(second))
	})
}

// Two replicas draining together deliver each bot message once and fan each
// message out once.
func (s *BotRelayTestSuite) TestTwoReplicasPublishEachBotMessageOnce() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		route := newScriptedRoute("ok")
		a := s.newRig(ctx, svc, route, true)
		b := s.newRig(ctx, svc, route, true)

		botRoom := a.h.seedBotRoom(ctx, t, botOwner, botPerson)
		var ids []string
		for range 30 {
			ids = append(ids, a.botMessage(ctx, t, botRoom, "x"))
		}

		var wg sync.WaitGroup
		for _, relay := range []*events.OutboxRelay{a.delivery, b.delivery} {
			wg.Go(func() { require.NoError(t, relay.Drain(ctx)) })
		}
		wg.Wait()
		for _, relay := range []*events.OutboxRelay{a.bot, b.bot} {
			wg.Go(func() { require.NoError(t, relay.Drain(ctx)) })
		}
		wg.Wait()

		seen := map[string]int{}
		for _, id := range route.published() {
			seen[id]++
		}
		for _, id := range ids {
			require.Equal(t, 1, seen[id], "published once: %s", id)
			require.Equal(t, 1, a.emitter.count(id)+b.emitter.count(id), "fanned out once: %s", id)
			require.True(t, a.row(ctx, t, id).Dispatched)
		}
	})
}

// A route that cannot be opened does not stop chat: ordinary messages flow,
// the bot message waits without losing an attempt, and the next pass opens the
// route again.
func (s *BotRelayTestSuite) TestUnreachableRouteRecovers() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		route := newScriptedRoute("ok")
		g := s.newRig(ctx, svc, route, false)
		g.qm.failOpens(errors.New("dial tcp: connection refused"))

		botRoom := g.h.seedBotRoom(ctx, t, botOwner, botPerson)
		botEvent := g.botMessage(ctx, t, botRoom, "hello")
		ordinary := g.ordinary(ctx, t, 2)

		require.NoError(t, g.delivery.Drain(ctx))
		require.NoError(t, g.bot.Drain(ctx))
		for _, id := range ordinary {
			require.True(t, g.row(ctx, t, id).Dispatched)
		}
		require.Equal(t, int32(1), g.qm.adds.Load())
		held := g.row(ctx, t, botEvent)
		require.False(t, held.Dispatched)
		require.Zero(t, held.Attempts)

		g.qm.addErr.Store((*failedOpenError)(nil))
		g.dueAgain(ctx, t)
		require.NoError(t, g.bot.Drain(ctx))
		require.Equal(t, int32(2), g.qm.adds.Load(), "the route is opened again on a later pass")
		require.True(t, g.row(ctx, t, botEvent).Dispatched)
		require.Equal(t, []string{botEvent}, route.published())
	})
}

// With Frame's real queue manager a failed open leaves nothing that makes the
// next open a no-op: every pass really tries again, with or without the manager
// having been initialised.
func (s *BotRelayTestSuite) TestRealQueueManagerRetriesFailedOpen() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, initialised := range []bool{false, true} {
			ctx, svc := s.CreateService(t, dep)
			workMan := svc.WorkManager()
			dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
			roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
			eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
			outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

			qm := queue.NewQueueManager(ctx, workMan)
			if initialised {
				require.NoError(t, qm.Init(ctx))
			}
			const uri = "nats://user:hunter2@127.0.0.1:1/bot"
			fp := events.NewRoomEventFactPublisher(roomRepo, eventRepo, qm, "", map[string]string{botOwner: uri})
			h := &factHarness{roomRepo: roomRepo, eventRepo: eventRepo, outbox: outboxRepo}
			room := h.seedBotRoom(ctx, t, botOwner, botPerson)
			eventID := h.seedEventFrom(ctx, t, room, botPerson, textPayload("hi"))
			link := &eventsv1.Link{
				EventId: eventID, RoomId: room,
				Source: &eventsv1.Subscription{ContactLink: &commonv1.ContactLink{ProfileId: botPerson}},
			}

			for attempt := range 3 {
				err := fp.Publish(ctx, link)
				var down *events.RouteDownError
				require.ErrorAs(t, err, &down, "initialised=%v attempt %d", initialised, attempt)
				require.NotContains(t, err.Error(), "hunter2", "the URI's credentials never reach an error")
				require.NotContains(t, err.Error(), "not initialized", "a failed open is retried, not remembered")
				pub, getErr := qm.GetPublisher(events.BotRoomQueueName(botOwner))
				if getErr == nil {
					require.False(t, pub.Initiated())
				}
			}
		}
	})
}

func TestBotRelayAbsentWithoutRoutes(t *testing.T) {
	fp := events.NewRoomEventFactPublisher(nil, nil, nil, "chat.room.event.published", nil)
	require.Nil(t, events.NewOutboxRelay(nil, nil, fp).BotRelay(), "no routes, no second consumer")
	require.Nil(t, events.NewOutboxRelay(nil, nil, nil).BotRelay())
}
