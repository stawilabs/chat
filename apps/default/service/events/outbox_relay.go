package events

import (
	"context"
	"time"

	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
)

const (
	// defaultRelayInterval is how often the relay polls for pending outbox rows.
	defaultRelayInterval = 200 * time.Millisecond
	// defaultRelayGrace is how old a row must be before the relay dispatches it.
	// Zero because the relay is the sole publisher (no inline emit to race).
	defaultRelayGrace = 0
	// defaultRelayBatch caps how many rows are dispatched per tick.
	defaultRelayBatch = 500
	// MaxOutboxAttempts is how many failed passes a row gets before the relay
	// gives up on it. With the backoff below that is roughly 25 minutes.
	MaxOutboxAttempts = 12
	// relayRetryBase and relayRetryMax bound the backoff of a failing row.
	relayRetryBase = time.Second
	relayRetryMax  = 5 * time.Minute
	// relayClaimLease is how long a pass holds the rows it claimed. Every
	// replica runs the relay; the claim keeps them from relaying a row twice.
	relayClaimLease = 30 * time.Second
)

// OutboxRelay drains the durable room_outbox table into the fan-out pipeline. It
// is the SOLE publisher of RoomOutboxLoggingEventName: SendEvents persists an
// event and its outbox row atomically, and this relay emits it asynchronously,
// so a crash can never leave a persisted event undelivered. Delivery is
// at-least-once; downstream consumers must be idempotent.
type OutboxRelay struct {
	outboxRepo    repository.RoomOutboxRepository
	eventsManager frevents.Manager
	factPublisher *RoomEventFactPublisher
	interval      time.Duration
	grace         time.Duration
	batch         int
}

// NewOutboxRelay creates an OutboxRelay with default polling parameters.
// factPublisher may be nil, in which case no room facts are published.
func NewOutboxRelay(
	outboxRepo repository.RoomOutboxRepository,
	eventsManager frevents.Manager,
	factPublisher *RoomEventFactPublisher,
) *OutboxRelay {
	return &OutboxRelay{
		outboxRepo:    outboxRepo,
		eventsManager: eventsManager,
		factPublisher: factPublisher,
		interval:      defaultRelayInterval,
		grace:         defaultRelayGrace,
		batch:         defaultRelayBatch,
	}
}

// Run drives the relay loop until ctx is cancelled, then returns nil. It
// satisfies frame's background-consumer contract (func(context.Context) error)
// so the relay is owned by the service worker pool and stops on graceful
// shutdown — no manually-managed goroutine, fully portable across runtimes.
func (r *OutboxRelay) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := r.Drain(ctx); err != nil {
				util.Log(ctx).WithError(err).Warn("outbox relay drain failed")
			}
		}
	}
}

// Drain dispatches one batch of pending outbox rows and marks them dispatched.
// Exported so it can be exercised directly in tests; Run calls it on each tick.
func (r *OutboxRelay) Drain(ctx context.Context) error {
	rows, err := r.outboxRepo.ClaimPending(ctx, time.Now().Add(-r.grace), r.batch, relayClaimLease)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}

	dispatched := make([]string, 0, len(rows))
	for _, row := range rows {
		link := &eventsv1.Link{}
		if umErr := protojson.Unmarshal(row.Payload, link); umErr != nil {
			// Unrecoverable payload — mark dispatched so it can't loop forever.
			util.Log(ctx).WithError(umErr).WithField("event_id", row.EventID).
				Error("outbox row has unparseable payload; dropping")
			dispatched = append(dispatched, row.EventID)
			continue
		}
		// A row that already reached the delivery pipeline is only here
		// because its room fact failed: never fan it out again.
		if !row.Emitted {
			if emitErr := r.eventsManager.Emit(ctx, RoomOutboxLoggingEventName, link); emitErr != nil {
				r.recordFailure(ctx, row, false, emitErr)
				continue
			}
		}
		// The durable room fact is published after the delivery pipeline, and
		// only once the row is about to be marked dispatched, so it inherits
		// the relay's guarantees: one fact per outbox row, at least once.
		// Chat delivery is never held up by the fact sink; a failing sink
		// only retries this row's fact, with backoff.
		if factErr := r.publishFact(ctx, link); factErr != nil {
			r.recordFailure(ctx, row, true, factErr)
			continue
		}
		dispatched = append(dispatched, row.EventID)
	}
	return r.outboxRepo.MarkDispatched(ctx, dispatched)
}

// recordFailure backs a failed row off, or gives up on it once it has failed
// MaxOutboxAttempts times, so one bad row can never hold the queue.
func (r *OutboxRelay) recordFailure(ctx context.Context, row *models.RoomOutbox, emitted bool, cause error) {
	emitted = emitted || row.Emitted
	attempts := row.Attempts + 1
	log := util.Log(ctx).WithError(cause).WithFields(map[string]any{
		"event_id": row.EventID,
		"room_id":  row.RoomID,
		"attempts": attempts,
		"emitted":  emitted,
	})

	if attempts >= MaxOutboxAttempts {
		log.Error("outbox relay giving up on row after repeated failures; dead-lettered in room_outbox")
		if err := r.outboxRepo.GiveUp(ctx, row.EventID, emitted, cause.Error()); err != nil {
			log.WithError(err).Error("outbox relay could not record giving up on row")
		}
		return
	}

	retryAt := time.Now().Add(relayBackoff(attempts))
	log.WithField("retry_at", retryAt).Warn("outbox relay pass failed; will retry")
	if err := r.outboxRepo.RecordFailure(ctx, row.EventID, emitted, cause.Error(), retryAt); err != nil {
		log.WithError(err).Error("outbox relay could not record row failure")
	}
}

// relayBackoff is the delay before a row's next pass after its nth failure.
func relayBackoff(attempts int) time.Duration {
	delay := relayRetryBase
	for i := 1; i < attempts && delay < relayRetryMax; i++ {
		delay *= 2
	}
	return min(delay, relayRetryMax)
}

// publishFact emits chat.room.event.published for rooms that opted in.
func (r *OutboxRelay) publishFact(ctx context.Context, link *eventsv1.Link) error {
	if r.factPublisher == nil {
		return nil
	}
	return r.factPublisher.Publish(ctx, link)
}
