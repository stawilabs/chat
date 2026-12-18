package events_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/stawilabs/chat/apps/default/service/events"
	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/tests"
)

type OutboxRelayTestSuite struct {
	tests.BaseTestSuite
}

func TestOutboxRelayTestSuite(t *testing.T) {
	suite.Run(t, new(OutboxRelayTestSuite))
}

func (s *OutboxRelayTestSuite) TestDrainDispatchesAndDropsPoison() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan := svc.WorkManager()
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)
		relay := events.NewOutboxRelay(outboxRepo, svc.EventsManager(), nil)

		// A valid pending row: drain must emit it and mark it dispatched.
		link := &eventsv1.Link{EventId: util.IDString(), RoomId: util.IDString()}
		payload, mErr := protojson.Marshal(link)
		require.NoError(t, mErr)
		good := &models.RoomOutbox{EventID: link.GetEventId(), RoomID: link.GetRoomId(), Payload: payload}
		good.GenID(ctx)
		require.NoError(t, outboxRepo.Create(ctx, good))

		// A poison row (unparseable payload): drain must drop it (mark dispatched)
		// rather than loop on it forever.
		poison := &models.RoomOutbox{EventID: util.IDString(), RoomID: util.IDString(), Payload: []byte("not-json")}
		poison.GenID(ctx)
		require.NoError(t, outboxRepo.Create(ctx, poison))

		require.NoError(t, relay.Drain(ctx))

		pending, err := outboxRepo.ListPending(ctx, time.Now().Add(time.Hour), 100)
		require.NoError(t, err)
		for _, row := range pending {
			s.NotEqual(good.EventID, row.EventID, "valid row should be dispatched")
			s.NotEqual(poison.EventID, row.EventID, "poison row should be dropped")
		}
	})
}

// countingEmitter counts what the relay hands to the delivery pipeline.
type countingEmitter struct {
	frevents.Manager
	emitted map[string]int
}

func (c *countingEmitter) Emit(ctx context.Context, name string, payload any) error {
	if link, ok := payload.(*eventsv1.Link); ok {
		c.emitted[link.GetEventId()]++
	}
	return c.Manager.Emit(ctx, name, payload)
}

// failingFactPublisher refuses every room fact.
type failingFactPublisher struct {
	recordingPublisher
}

func (f *failingFactPublisher) Publish(context.Context, any, ...map[string]string) error {
	return errors.New("fact sink unavailable")
}

type failingQueueManager struct {
	stubQueueManager
	publisher queue.Publisher
}

func (m *failingQueueManager) GetPublisher(string) (queue.Publisher, error) { return m.publisher, nil }

func (s *OutboxRelayTestSuite) outboxRow(
	ctx context.Context,
	t *testing.T,
	dbPool pool.Pool,
	eventID string,
) *models.RoomOutbox {
	t.Helper()
	row := &models.RoomOutbox{}
	require.NoError(t, dbPool.DB(ctx, false).Where("event_id = ?", eventID).First(row).Error)
	return row
}

// A row whose room fact keeps failing is fanned out once, backs off without
// holding newer rows, and is given up on after MaxOutboxAttempts.
func (s *OutboxRelayTestSuite) TestFailingFactDoesNotRefanOutOrBlockTheQueue() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan := svc.WorkManager()
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)

		roomRepo := repository.NewRoomRepository(ctx, dbPool, workMan)
		eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)
		factPublisher := events.NewRoomEventFactPublisher(roomRepo, eventRepo,
			&failingQueueManager{publisher: &failingFactPublisher{}}, factQueueName, nil)
		emitter := &countingEmitter{Manager: svc.EventsManager(), emitted: map[string]int{}}
		relay := events.NewOutboxRelay(outboxRepo, emitter, factPublisher)
		h := &factHarness{roomRepo: roomRepo, eventRepo: eventRepo, outbox: outboxRepo}

		groupRoom := h.seedRoom(ctx, t, data.JSONMap{events.GroupMetadataKey: util.IDString()})
		stuckID := h.seedEvent(ctx, t, groupRoom, votePayload("motion-1", "yes"))
		plainRoom := h.seedRoom(ctx, t, data.JSONMap{})
		laterID := h.seedEvent(ctx, t, plainRoom, votePayload("motion-2", "no"))

		require.NoError(t, relay.Drain(ctx))

		later := s.outboxRow(ctx, t, dbPool, laterID)
		require.True(t, later.Dispatched, "a newer row is not held behind a failing one")
		stuck := s.outboxRow(ctx, t, dbPool, stuckID)
		require.False(t, stuck.Dispatched)
		require.True(t, stuck.Emitted)
		require.Equal(t, 1, stuck.Attempts)
		require.Contains(t, stuck.LastError, "fact sink unavailable")
		require.Greater(t, stuck.NextAttemptAt, time.Now().UnixMilli(), "a failing row backs off")

		// While backing off the row is not taken again.
		require.NoError(t, relay.Drain(ctx))
		require.Equal(t, 1, s.outboxRow(ctx, t, dbPool, stuckID).Attempts)

		for range events.MaxOutboxAttempts {
			require.NoError(t, dbPool.DB(ctx, false).Table("room_outbox").
				Where("event_id = ?", stuckID).Update("next_attempt_at", 0).Error)
			require.NoError(t, relay.Drain(ctx))
		}

		stuck = s.outboxRow(ctx, t, dbPool, stuckID)
		require.True(t, stuck.Dispatched, "the relay gives up on the row")
		require.Equal(t, events.MaxOutboxAttempts, stuck.Attempts)
		require.Equal(t, 1, emitter.emitted[stuckID], "retrying the fact never fans the event out again")
		require.Equal(t, 1, emitter.emitted[laterID])
	})
}

// A fact for a room that no longer exists is skipped, not retried.
func (s *OutboxRelayTestSuite) TestFactForMissingRoomIsSkipped() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan := svc.WorkManager()
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)

		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)
		publisher := &recordingPublisher{}
		factPublisher := events.NewRoomEventFactPublisher(
			repository.NewRoomRepository(ctx, dbPool, workMan),
			repository.NewRoomEventRepository(ctx, dbPool, workMan),
			&stubQueueManager{publisher: publisher}, factQueueName, nil)
		relay := events.NewOutboxRelay(outboxRepo, svc.EventsManager(), factPublisher)

		link := &eventsv1.Link{EventId: util.IDString(), RoomId: util.IDString()}
		payload, err := protojson.Marshal(link)
		require.NoError(t, err)
		row := &models.RoomOutbox{EventID: link.GetEventId(), RoomID: link.GetRoomId(), Payload: payload}
		row.GenID(ctx)
		require.NoError(t, outboxRepo.Create(ctx, row))

		require.NoError(t, relay.Drain(ctx))

		got := s.outboxRow(ctx, t, dbPool, link.GetEventId())
		require.True(t, got.Dispatched)
		require.Zero(t, got.Attempts)
		require.Empty(t, publisher.published)
	})
}

// Two replicas draining at once relay each row exactly once.
func (s *OutboxRelayTestSuite) TestConcurrentRelaysFanEachRowOutOnce() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan := svc.WorkManager()
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

		const rowCount = 40
		ids := make([]string, 0, rowCount)
		for range rowCount {
			link := &eventsv1.Link{EventId: util.IDString(), RoomId: util.IDString()}
			payload, err := protojson.Marshal(link)
			require.NoError(t, err)
			row := &models.RoomOutbox{EventID: link.GetEventId(), RoomID: link.GetRoomId(), Payload: payload}
			row.GenID(ctx)
			require.NoError(t, outboxRepo.Create(ctx, row))
			ids = append(ids, row.EventID)
		}

		emitter := &lockedCountingEmitter{Manager: svc.EventsManager(), emitted: map[string]int{}}
		var wg sync.WaitGroup
		for range 4 {
			relay := events.NewOutboxRelay(outboxRepo, emitter, nil)
			wg.Go(func() { require.NoError(t, relay.Drain(ctx)) })
		}
		wg.Wait()

		for _, id := range ids {
			require.Equal(t, 1, emitter.count(id), "row %s", id)
		}
	})
}

type lockedCountingEmitter struct {
	frevents.Manager
	mu      sync.Mutex
	emitted map[string]int
}

func (c *lockedCountingEmitter) Emit(ctx context.Context, name string, payload any) error {
	if link, ok := payload.(*eventsv1.Link); ok {
		c.mu.Lock()
		c.emitted[link.GetEventId()]++
		c.mu.Unlock()
	}
	return c.Manager.Emit(ctx, name, payload)
}

func (c *lockedCountingEmitter) count(eventID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.emitted[eventID]
}
