package repository

import (
	"context"
	"time"

	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/stawilabs/chat/apps/default/service/models"
)

// room_outbox columns the relay's failure bookkeeping writes.
const (
	outboxColAttempts      = "attempts"
	outboxColEmitted       = "emitted"
	outboxColLastError     = "last_error"
	outboxColNextAttemptAt = "next_attempt_at"
	outboxColClaimToken    = "claim_token"
)

type roomOutboxRepository struct {
	datastore.BaseRepository[*models.RoomOutbox]
}

// NewRoomOutboxRepository creates a new room outbox repository instance.
func NewRoomOutboxRepository(ctx context.Context, dbPool pool.Pool, workMan workerpool.Manager) RoomOutboxRepository {
	return &roomOutboxRepository{
		BaseRepository: datastore.NewBaseRepository[*models.RoomOutbox](
			ctx, dbPool, workMan, func() *models.RoomOutbox { return &models.RoomOutbox{} },
		),
	}
}

// SaveEventsWithOutbox persists events and their outbox rows in a SINGLE
// transaction. For each event it does an ON CONFLICT DO NOTHING insert; when the
// event is newly inserted it also inserts the matching outbox row (payloads keyed
// by event ID). Because both writes share one transaction, an event can never be
// committed without a durable record of the intent to deliver it — closing the
// crash-between-commit-and-publish gap. Returns the set of newly-inserted IDs.
func (r *roomOutboxRepository) SaveEventsWithOutbox(
	ctx context.Context,
	events []*models.RoomEvent,
	payloads map[string][]byte,
) (map[string]bool, error) {
	insertedIDs := make(map[string]bool, len(events))
	if len(events) == 0 {
		return insertedIDs, nil
	}

	db := r.Pool().DB(ctx, false)
	err := db.Transaction(func(tx *gorm.DB) error {
		for _, event := range events {
			res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(event)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				// Duplicate event (concurrent insert) — the winning insert owns
				// the outbox row, so skip it here.
				continue
			}

			outbox := &models.RoomOutbox{
				EventID: event.GetID(),
				RoomID:  event.RoomID,
				Payload: payloads[event.GetID()],
			}
			outbox.GenID(ctx)
			if obErr := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "event_id"}},
				DoNothing: true,
			}).Create(outbox).Error; obErr != nil {
				return obErr
			}

			insertedIDs[event.GetID()] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return insertedIDs, nil
}

// ListPending returns undispatched outbox rows created at or before olderThan
// whose backoff has elapsed, oldest first, capped at limit. It reads the
// primary and claims nothing; the relay uses ClaimPending.
func (r *roomOutboxRepository) ListPending(
	ctx context.Context,
	olderThan time.Time,
	limit int,
) ([]*models.RoomOutbox, error) {
	var rows []*models.RoomOutbox
	err := r.pendingQuery(ctx, olderThan, time.Now(), limit).Find(&rows).Error
	return rows, err
}

// ClaimPending claims up to limit relayable rows for one relay pass and
// returns them, oldest first. The claim is a conditional update on the
// primary: a row is taken only while it is undispatched and its
// next_attempt_at has passed, and taking it pushes next_attempt_at out by
// lease. A concurrent pass on another replica therefore cannot take the same
// row; if this pass dies, the row is free again once the lease runs out.
func (r *roomOutboxRepository) ClaimPending(
	ctx context.Context,
	olderThan time.Time,
	limit int,
	lease time.Duration,
) ([]*models.RoomOutbox, error) {
	return r.ClaimStage(ctx, olderThan, limit, lease, OutboxStageAny)
}

// ClaimStage is ClaimPending limited to rows in the given stage.
func (r *roomOutboxRepository) ClaimStage(
	ctx context.Context,
	olderThan time.Time,
	limit int,
	lease time.Duration,
	stage OutboxStage,
) ([]*models.RoomOutbox, error) {
	now := time.Now()
	var ids []string
	query := r.pendingQuery(ctx, olderThan, now, limit)
	switch stage {
	case OutboxStageNew:
		query = query.Where("emitted = ?", false)
	case OutboxStageEmitted:
		query = query.Where("emitted = ?", true)
	case OutboxStageAny:
	}
	if err := query.Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}

	token := util.IDString()
	db := r.Pool().DB(ctx, false)
	claim := db.Table("room_outbox").
		Where("id IN ? AND dispatched = ? AND next_attempt_at <= ?", ids, false, now.UnixMilli()).
		Updates(map[string]any{
			outboxColClaimToken:    token,
			outboxColNextAttemptAt: now.Add(lease).UnixMilli(),
		})
	if claim.Error != nil {
		return nil, claim.Error
	}
	if claim.RowsAffected == 0 {
		return nil, nil
	}

	var rows []*models.RoomOutbox
	err := db.Where("id IN ? AND claim_token = ?", ids, token).
		Order("created_at ASC").
		Find(&rows).Error
	return rows, err
}

func (r *roomOutboxRepository) pendingQuery(ctx context.Context, olderThan, now time.Time, limit int) *gorm.DB {
	query := r.Pool().DB(ctx, false).
		Model(&models.RoomOutbox{}).
		Where("dispatched = ? AND created_at <= ? AND next_attempt_at <= ?",
			false, olderThan, now.UnixMilli()).
		Order("created_at ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	return query
}

// HandOff records rows as fanned out but not dispatched, due at once, so the
// consumer of OutboxStageEmitted takes them. It never touches attempts.
func (r *roomOutboxRepository) HandOff(ctx context.Context, eventIDs []string) error {
	if len(eventIDs) == 0 {
		return nil
	}
	return r.Pool().DB(ctx, false).
		Table("room_outbox").
		Where("event_id IN ? AND dispatched = ?", eventIDs, false).
		Updates(map[string]any{
			outboxColEmitted:       true,
			outboxColNextAttemptAt: time.Now().UnixMilli(),
			outboxColClaimToken:    "",
		}).Error
}

// Defer releases claimed rows until retryAt. Unlike RecordFailure it counts no
// attempt: the row did nothing wrong, its destination is down.
func (r *roomOutboxRepository) Defer(ctx context.Context, eventIDs []string, retryAt time.Time) error {
	if len(eventIDs) == 0 {
		return nil
	}
	return r.Pool().DB(ctx, false).
		Table("room_outbox").
		Where("event_id IN ? AND dispatched = ?", eventIDs, false).
		Updates(map[string]any{
			outboxColNextAttemptAt: retryAt.UnixMilli(),
			outboxColClaimToken:    "",
		}).Error
}

// RecordFailure counts a failed relay pass on a row and holds it back until
// retryAt. emitted records that the row already reached the delivery pipeline.
func (r *roomOutboxRepository) RecordFailure(
	ctx context.Context,
	eventID string,
	emitted bool,
	lastError string,
	retryAt time.Time,
) error {
	return r.Pool().DB(ctx, false).
		Table("room_outbox").
		Where("event_id = ?", eventID).
		Updates(map[string]any{
			outboxColAttempts:      gorm.Expr("attempts + 1"),
			outboxColEmitted:       emitted,
			outboxColLastError:     lastError,
			outboxColNextAttemptAt: retryAt.UnixMilli(),
		}).Error
}

// GiveUp records a row's final failure and takes it out of the relay's queue.
// The row stays in room_outbox, with its attempts and last error, for
// forensics and manual replay.
func (r *roomOutboxRepository) GiveUp(ctx context.Context, eventID string, emitted bool, lastError string) error {
	return r.Pool().DB(ctx, false).
		Table("room_outbox").
		Where("event_id = ?", eventID).
		Updates(map[string]any{
			outboxColAttempts:  gorm.Expr("attempts + 1"),
			outboxColEmitted:   emitted,
			outboxColLastError: lastError,
			"dispatched":       true,
			"dispatched_at":    time.Now().UnixMilli(),
		}).Error
}

// DeleteByEventID removes the outbox row for an event, used when an event is
// rolled back after persistence (e.g. call-state finalization failure).
func (r *roomOutboxRepository) DeleteByEventID(ctx context.Context, eventID string) error {
	return r.Pool().DB(ctx, false).
		Where("event_id = ?", eventID).
		Delete(&models.RoomOutbox{}).Error
}

// MarkDispatched marks the given outbox rows (by event ID) as dispatched.
func (r *roomOutboxRepository) MarkDispatched(ctx context.Context, eventIDs []string) error {
	if len(eventIDs) == 0 {
		return nil
	}
	return r.Pool().DB(ctx, false).
		Table("room_outbox").
		Where("event_id IN ?", eventIDs).
		Updates(map[string]any{"dispatched": true, "dispatched_at": time.Now().UnixMilli()}).
		Error
}
