package repository

import (
	"context"
	"time"

	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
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
// whose backoff has elapsed, oldest first, capped at limit. The olderThan grace
// period avoids racing the optimistic inline emit on the hot path.
func (r *roomOutboxRepository) ListPending(
	ctx context.Context,
	olderThan time.Time,
	limit int,
) ([]*models.RoomOutbox, error) {
	var rows []*models.RoomOutbox
	query := r.Pool().DB(ctx, true).
		Where("dispatched = ? AND created_at <= ? AND next_attempt_at <= ?",
			false, olderThan, time.Now().UnixMilli()).
		Order("created_at ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	err := query.Find(&rows).Error
	return rows, err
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
