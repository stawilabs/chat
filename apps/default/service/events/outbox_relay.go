package events

import (
	"context"
	"errors"
	"sync"
	"time"

	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	frevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/stawilabs/chat/apps/default/service/models"
	"github.com/stawilabs/chat/apps/default/service/repository"
)

const (
	logFieldEventID = "event_id"
	logFieldOwner   = "owner"
	logFieldRoomID  = "room_id"

	// defaultRelayInterval is how often the relay polls for pending outbox rows.
	defaultRelayInterval = 200 * time.Millisecond
	// defaultRelayGrace is how old a row must be before the relay dispatches it.
	// Zero because the relay is the sole publisher (no inline emit to race).
	defaultRelayGrace = 0
	// defaultRelayBatch caps how many rows are dispatched per tick.
	defaultRelayBatch = 500
	// MaxOutboxAttempts is how many failed passes a row gets before the relay
	// gives up on it. With the backoff below that is about 18.5 minutes.
	MaxOutboxAttempts = 12
	// relayRetryBase and relayRetryMax bound the backoff of a failing row.
	relayRetryBase = time.Second
	relayRetryMax  = 5 * time.Minute
	// relayClaimLease is how long a pass holds the rows it claimed. Every
	// replica runs the relay; the claim keeps them from relaying a row twice.
	relayClaimLease = 30 * time.Second
	// botPassBudget is how long a bot pass works before it lets the rest of its
	// rows go; well inside relayClaimLease, so no other replica takes rows this
	// pass still holds.
	botPassBudget = 15 * time.Second
	// botRouteRetryBase and botRouteRetryMax bound how long a failing bot route is
	// left alone, doubling per consecutive failure.
	botRouteRetryBase = time.Second
	botRouteRetryMax  = 30 * time.Second
	// botChargedStreak is how many rows may fail in a row, after the route
	// delivered, before the route is left alone for a while.
	botChargedStreak = 3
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

	// stage is which rows this relay claims. With bot routes the delivery relay
	// takes only rows not yet fanned out and the bot relay takes the rest.
	stage repository.OutboxStage
	// bot is set on the bot relay, which publishes and never fans out.
	bot    bool
	routes routeHealth
}

// routeHealth remembers which bot routes are being left alone, and until when.
type routeHealth struct {
	mu    sync.Mutex
	state map[string]*routeState
}

type routeState struct {
	failures int
	until    time.Time
	// suspectRooms are the rooms of every row that failed since the route last
	// delivered. The next probe is a row from a room not in the set where there
	// is one, so no number of rows that can never be published can be the
	// route's only probe. Bounded by maxSuspectRooms.
	suspectRooms map[string]bool
}

func (h *routeHealth) down(owner string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state[owner]
	return st != nil && time.Now().Before(st.until)
}

// maxSuspectRooms bounds the rooms remembered per route.
const maxSuspectRooms = 256

// suspect remembers row's room as one that failed since the route last delivered.
func (h *routeHealth) suspect(owner string, row *models.RoomOutbox) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.suspectLocked(owner, row)
}

func (h *routeHealth) suspectLocked(owner string, row *models.RoomOutbox) {
	if h.state == nil {
		h.state = map[string]*routeState{}
	}
	st := h.state[owner]
	if st == nil {
		st = &routeState{}
		h.state[owner] = st
	}
	if st.suspectRooms == nil || len(st.suspectRooms) >= maxSuspectRooms {
		st.suspectRooms = map[string]bool{}
	}
	st.suspectRooms[row.RoomID] = true
}

// probeFirst keeps the claim order, except that when the first row is from a
// suspect room, the first row from a room that is not suspect goes ahead of it
// and probes the route. Only different rooms (different people) are ever
// reordered, so one person's messages keep their order. When every room in the
// pass has been tried, the suspects are forgotten and the order is kept.
func (h *routeHealth) probeFirst(rows []*models.RoomOutbox) []*models.RoomOutbox {
	h.mu.Lock()
	defer h.mu.Unlock()
	suspects := map[string]bool{}
	for _, st := range h.state {
		for room := range st.suspectRooms {
			suspects[room] = true
		}
	}
	if len(suspects) == 0 || len(rows) == 0 || !suspects[rows[0].RoomID] {
		return rows
	}
	for i, row := range rows {
		if suspects[row.RoomID] {
			continue
		}
		ordered := make([]*models.RoomOutbox, 0, len(rows))
		ordered = append(ordered, row)
		ordered = append(ordered, rows[:i]...)
		return append(ordered, rows[i+1:]...)
	}
	for _, st := range h.state {
		st.suspectRooms = nil
	}
	return rows
}

// fail records a failure on row's attempt and returns when the route may be
// tried again.
func (h *routeHealth) fail(owner string, row *models.RoomOutbox) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.suspectLocked(owner, row)
	st := h.state[owner]
	st.failures++
	delay := botRouteRetryBase
	for i := 1; i < st.failures && delay < botRouteRetryMax; i++ {
		delay *= 2
	}
	st.until = time.Now().Add(min(delay, botRouteRetryMax))
	return st.until
}

// until is when a route being left alone may be tried again.
func (h *routeHealth) until(owner string) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st := h.state[owner]; st != nil && time.Now().Before(st.until) {
		return st.until
	}
	return time.Now().Add(botRouteRetryBase)
}

func (h *routeHealth) ok(owner string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.state, owner)
}

// NewOutboxRelay creates an OutboxRelay with default polling parameters.
// factPublisher may be nil, in which case no room facts are published.
//
// When the fact publisher has bot routes, the relay never publishes to them
// itself: it hands such a row over (fanned out, not dispatched) and takes only
// rows not yet fanned out. BotRelay returns the relay that publishes the
// handed-over rows.
func NewOutboxRelay(
	outboxRepo repository.RoomOutboxRepository,
	eventsManager frevents.Manager,
	factPublisher *RoomEventFactPublisher,
) *OutboxRelay {
	relay := &OutboxRelay{
		outboxRepo:    outboxRepo,
		eventsManager: eventsManager,
		factPublisher: factPublisher,
		interval:      defaultRelayInterval,
		grace:         defaultRelayGrace,
		batch:         defaultRelayBatch,
		stage:         repository.OutboxStageAny,
	}
	if factPublisher.HasBotRoutes() {
		relay.stage = repository.OutboxStageNew
	}
	return relay
}

// BotRelay returns the second consumer, which publishes rows the delivery
// relay handed over (and retries room facts of rows already fanned out). It is
// nil when there are no bot routes, and then must not be registered.
func (r *OutboxRelay) BotRelay() *OutboxRelay {
	if !r.factPublisher.HasBotRoutes() {
		return nil
	}
	return &OutboxRelay{
		outboxRepo:    r.outboxRepo,
		factPublisher: r.factPublisher,
		interval:      r.interval,
		grace:         r.grace,
		batch:         r.batch,
		stage:         repository.OutboxStageEmitted,
		bot:           true,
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
	var rows []*models.RoomOutbox
	var err error
	if r.stage == repository.OutboxStageAny {
		rows, err = r.outboxRepo.ClaimPending(ctx, time.Now().Add(-r.grace), r.batch, relayClaimLease)
	} else {
		rows, err = r.outboxRepo.ClaimStage(ctx, time.Now().Add(-r.grace), r.batch, relayClaimLease, r.stage)
	}
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	if r.bot {
		return r.drainBot(ctx, rows)
	}

	var handedOff []string
	dispatched := make([]string, 0, len(rows))
	for _, row := range rows {
		link := &eventsv1.Link{}
		if umErr := protojson.Unmarshal(row.Payload, link); umErr != nil {
			// Unrecoverable payload — mark dispatched so it can't loop forever.
			util.Log(ctx).WithError(umErr).WithField(logFieldEventID, row.EventID).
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
		deferred, factErr := r.publishFact(ctx, link)
		if factErr != nil {
			r.recordFailure(ctx, row, true, factErr)
			continue
		}
		if deferred {
			// A bot route may be slow or down: never wait for it here.
			handedOff = append(handedOff, row.EventID)
			continue
		}
		dispatched = append(dispatched, row.EventID)
	}
	// Both writes run even if one fails, so rows already sent are not sent again.
	return errors.Join(
		r.outboxRepo.HandOff(ctx, handedOff),
		r.outboxRepo.MarkDispatched(ctx, dispatched),
	)
}

// drainBot publishes rows already fanned out. A bot route that fails is left
// alone for the rest of the pass and for a growing while after it; its rows are
// released without counting an attempt, so an outage of any length loses
// nothing. Only a failure of the row itself (room or event lookup, payload
// conversion) counts, and after MaxOutboxAttempts the row is given up on.
func (r *OutboxRelay) drainBot(ctx context.Context, rows []*models.RoomOutbox) error {
	start := time.Now()
	dispatched := make([]string, 0, len(rows))
	held := map[string][]string{} // retry time key -> event ids
	heldAt := map[string]time.Time{}
	hold := func(owner string, eventID string, until time.Time) {
		key := owner + "@" + until.Format(time.RFC3339Nano)
		held[key] = append(held[key], eventID)
		heldAt[key] = until
	}
	// A route that delivered something in this pass is not down: a failure
	// after that is the failing row's own.
	delivered := map[string]bool{}
	streak := map[string]int{} // failures charged to rows since the last delivery
	routeOK := func(owner string) {
		delivered[owner] = true
		streak[owner] = 0
		r.routes.ok(owner)
	}

	for _, row := range r.routes.probeFirst(rows) {
		link := &eventsv1.Link{}
		if umErr := protojson.Unmarshal(row.Payload, link); umErr != nil {
			util.Log(ctx).WithError(umErr).WithField(logFieldEventID, row.EventID).
				Error("outbox row has unparseable payload; dropping")
			dispatched = append(dispatched, row.EventID)
			continue
		}
		if time.Since(start) > botPassBudget {
			hold("", row.EventID, time.Now())
			continue
		}
		err := r.factPublisher.PublishWithGate(ctx, link, r.routes.down, routeOK)
		var down *RouteDownError
		var rejected *RowRejectedError
		switch {
		case err == nil:
			dispatched = append(dispatched, row.EventID)
		case errors.As(err, &rejected):
			r.giveUp(ctx, row, rejected)
		case errors.As(err, &down) && down.Cause == nil:
			hold(down.Owner, row.EventID, r.routes.until(down.Owner))
		case errors.As(err, &down) && delivered[down.Owner]:
			// The route took other messages in this pass, so this row is what
			// fails: it pays an attempt and its room is remembered, so the next
			// probe is somebody else's. Only after several such failures in a
			// row is the route left alone, in case it died just now.
			streak[down.Owner]++
			if streak[down.Owner] >= botChargedStreak {
				r.routes.fail(down.Owner, row)
			} else {
				r.routes.suspect(down.Owner, row)
			}
			r.recordFailure(ctx, row, true, err)
		case errors.As(err, &down):
			// Nothing got through: treat it as an outage. No attempt is used.
			until := r.routes.fail(down.Owner, row)
			util.Log(ctx).WithError(down.Cause).WithFields(map[string]any{
				logFieldOwner: down.Owner,
				"queue":       down.Queue,
				"retry_at":    until,
			}).Error("bot room route unavailable; its messages are held, not dropped")
			hold(down.Owner, row.EventID, until)
		default:
			r.recordFailure(ctx, row, true, err)
		}
	}
	// Every write runs even if one fails, so rows already published are marked.
	var errs []error
	for key, ids := range held {
		errs = append(errs, r.outboxRepo.Defer(ctx, ids, heldAt[key]))
	}
	errs = append(errs, r.outboxRepo.MarkDispatched(ctx, dispatched))
	return errors.Join(errs...)
}

// giveUp ends a row that can never be published, at once, without touching
// any route's state. The log carries ids and size, never content.
func (r *OutboxRelay) giveUp(ctx context.Context, row *models.RoomOutbox, cause *RowRejectedError) {
	log := util.Log(ctx).WithError(cause).WithFields(map[string]any{
		logFieldEventID: row.EventID,
		logFieldRoomID:  row.RoomID,
		"size":          cause.Size,
	})
	log.Error("outbox relay giving up on bot message that cannot be published; dead-lettered in room_outbox")
	if err := r.outboxRepo.GiveUp(ctx, row.EventID, true, cause.Error()); err != nil {
		log.WithError(err).Error("outbox relay could not record giving up on row")
	}
}

// recordFailure backs a failed row off, or gives up on it once it has failed
// MaxOutboxAttempts times, so one bad row can never hold the queue.
func (r *OutboxRelay) recordFailure(ctx context.Context, row *models.RoomOutbox, emitted bool, cause error) {
	emitted = emitted || row.Emitted
	attempts := row.Attempts + 1
	log := util.Log(ctx).WithError(cause).WithFields(map[string]any{
		logFieldEventID: row.EventID,
		logFieldRoomID:  row.RoomID,
		"attempts":      attempts,
		"emitted":       emitted,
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

// publishFact emits chat.room.event.published for rooms that opted in. With
// bot routes it reports a bot-room message as deferred instead of publishing it.
func (r *OutboxRelay) publishFact(ctx context.Context, link *eventsv1.Link) (bool, error) {
	if r.factPublisher == nil {
		return false, nil
	}
	if r.stage == repository.OutboxStageNew {
		return r.factPublisher.PublishUnlessBot(ctx, link)
	}
	return false, r.factPublisher.Publish(ctx, link)
}
