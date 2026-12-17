package repository_test

import (
	"sync"
	"testing"
	"time"

	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
	"github.com/stawilabs/chat/apps/default/tests"
)

type OutboxRepositoryTestSuite struct {
	tests.BaseTestSuite
}

func TestOutboxRepositoryTestSuite(t *testing.T) {
	suite.Run(t, new(OutboxRepositoryTestSuite))
}

func (s *OutboxRepositoryTestSuite) TestSaveEventsWithOutboxAtomicAndDrain() {
	frametests.WithTestDependencies(s.T(), nil, func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan, dbPool := s.GetRepoDeps(ctx, svc)
		eventRepo := repository.NewRoomEventRepository(ctx, dbPool, workMan)
		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

		roomID := util.IDString()
		ev := &models.RoomEvent{RoomID: roomID, EventType: 10, SenderID: util.IDString()}
		ev.GenID(ctx)
		payloads := map[string][]byte{ev.GetID(): []byte(`{"event_id":"x"}`)}

		// Atomic save: both the event and its outbox row are committed together.
		inserted, err := outboxRepo.SaveEventsWithOutbox(ctx, []*models.RoomEvent{ev}, payloads)
		require.NoError(t, err)
		s.True(inserted[ev.GetID()])

		// Event is persisted.
		gotEvent, err := eventRepo.GetByEventID(ctx, roomID, ev.GetID())
		require.NoError(t, err)
		s.Equal(ev.GetID(), gotEvent.GetID())

		// A matching, undispatched outbox row exists.
		pending, err := outboxRepo.ListPending(ctx, time.Now().Add(time.Hour), 100)
		require.NoError(t, err)
		found := false
		for _, row := range pending {
			if row.EventID == ev.GetID() {
				found = true
				s.False(row.Dispatched)
				s.Equal(payloads[ev.GetID()], row.Payload)
			}
		}
		s.True(found, "outbox row must exist for the saved event")

		// Re-saving the same event is idempotent: no new insert, still one row.
		inserted2, err := outboxRepo.SaveEventsWithOutbox(ctx, []*models.RoomEvent{ev}, payloads)
		require.NoError(t, err)
		s.False(inserted2[ev.GetID()], "duplicate event must not re-insert")

		// Relay drains it.
		require.NoError(t, outboxRepo.MarkDispatched(ctx, []string{ev.GetID()}))
		stillPending, err := outboxRepo.ListPending(ctx, time.Now().Add(time.Hour), 100)
		require.NoError(t, err)
		for _, row := range stillPending {
			s.NotEqual(ev.GetID(), row.EventID, "dispatched row must not be listed as pending")
		}
	})
}

// Every replica runs the relay: concurrent claims must split the pending rows
// between them, never hand one row to two passes.
func (s *OutboxRepositoryTestSuite) TestClaimPendingNeverHandsARowToTwoPasses() {
	frametests.WithTestDependencies(s.T(), nil, func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc := s.CreateService(t, dep)
		workMan, dbPool := s.GetRepoDeps(ctx, svc)
		outboxRepo := repository.NewRoomOutboxRepository(ctx, dbPool, workMan)

		const rowCount = 60
		want := make(map[string]bool, rowCount)
		for range rowCount {
			row := &models.RoomOutbox{EventID: util.IDString(), RoomID: util.IDString(), Payload: []byte(`{}`)}
			row.GenID(ctx)
			require.NoError(t, outboxRepo.Create(ctx, row))
			want[row.EventID] = true
		}

		const passes = 6
		claimed := make([][]*models.RoomOutbox, passes)
		errs := make([]error, passes)
		var wg sync.WaitGroup
		for i := range passes {
			wg.Go(func() {
				claimed[i], errs[i] = outboxRepo.ClaimPending(ctx, time.Now().Add(time.Hour), rowCount, time.Minute)
			})
		}
		wg.Wait()

		seen := make(map[string]int, rowCount)
		for i := range passes {
			require.NoError(t, errs[i])
			for _, row := range claimed[i] {
				seen[row.EventID]++
			}
		}
		for eventID := range want {
			require.LessOrEqual(t, seen[eventID], 1, "row %s was claimed by two passes", eventID)
		}

		// Claimed rows stay out of reach until their lease runs out.
		again, err := outboxRepo.ClaimPending(ctx, time.Now().Add(time.Hour), rowCount, time.Minute)
		require.NoError(t, err)
		for _, row := range again {
			require.Zero(t, seen[row.EventID], "a leased row was claimed again")
		}
		total := len(again)
		for _, n := range seen {
			total += n
		}
		require.Equal(t, rowCount, total, "every pending row is claimed exactly once")
	})
}
