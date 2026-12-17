package business

import (
	"context"
	"fmt"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ResyncRequiredMessage is the message of the FAILED_PRECONDITION stream error
// that tells a device its resume token is unusable and it must resync.
const ResyncRequiredMessage = "resume token could not be replayed; discard it and perform a full sync"

const (
	minResumeTokenTTL         = 15 * time.Minute
	emptyResumeCursorSentinel = "__empty__"
)

func (cm *connectionManager) resumeConnection(
	ctx context.Context,
	conn Connection,
	stream DeviceStream,
	hello *chatv1.StreamHello,
) (string, int, error) {
	if hello == nil || hello.GetResumeToken() == "" {
		return "", 0, nil
	}

	cursor, err := cm.resolveResumeCursor(
		ctx,
		conn.Metadata().ProfileID,
		conn.Metadata().DeviceID,
		hello.GetResumeToken(),
	)
	if err != nil {
		return "", 0, err
	}

	if cursor == "" {
		return "", 0, nil
	}

	replayedCursor, replayedCount, err := cm.replayMissedEvents(ctx, conn, stream, cursor)
	if err != nil {
		return "", 0, err
	}

	return replayedCursor, replayedCount, nil
}

// signalResync tells a device that its resume token could not be replayed, so
// it must drop the token and fetch its rooms' history again. The stream stays
// open. It returns an error only when the signal itself could not be sent.
func (cm *connectionManager) signalResync(
	ctx context.Context,
	conn Connection,
	stream DeviceStream,
	cause error,
) error {
	util.Log(ctx).WithError(cause).WithFields(map[string]any{
		keyProfileID: conn.Metadata().ProfileID,
		keyDeviceID:  conn.Metadata().DeviceID,
	}).Warn("resume replay failed; connection kept and client told to resync")

	response := &chatv1.StreamResponse{
		Id:        util.IDString(),
		Timestamp: timestamppb.Now(),
		Payload: &chatv1.StreamResponse_Error{Error: &commonv1.ErrorDetail{
			Code:    int32(connect.CodeFailedPrecondition),
			Message: ResyncRequiredMessage,
		}},
	}
	if err := stream.Send(response); err != nil {
		return fmt.Errorf("%w: %w", ErrStreamSendFailed, err)
	}
	return nil
}

func (cm *connectionManager) resolveResumeCursor(
	ctx context.Context,
	profileID string,
	deviceID string,
	token string,
) (string, error) {
	if token == "" {
		return "", nil
	}

	lookupCtx, cancel := context.WithTimeout(ctx, resumeLookupTimeout)
	defer cancel()

	if cm.resume != nil {
		if cursor, err := cm.lookupCachedCursor(lookupCtx, profileID, deviceID, token); cursor != "" || err != nil {
			return cursor, err
		}
	}

	if cm.replayCli == nil {
		return "", connect.NewError(connect.CodeFailedPrecondition, "resume replay unavailable")
	}

	cursor, found, err := cm.replayCli.ResolveCursor(lookupCtx, profileID, deviceID, token)
	if err != nil {
		return "", fmt.Errorf("failed to resolve resume token: %w", err)
	}
	if found {
		return cursor, nil
	}

	util.Log(ctx).WithFields(map[string]any{
		keyProfileID:   profileID,
		keyDeviceID:    deviceID,
		"resume_token": token,
	}).Warn("resume token could not be resolved; client must resync")
	return "", connect.NewError(
		connect.CodeFailedPrecondition,
		"resume token is invalid or expired; perform a full sync and reconnect",
	)
}

//nolint:gocognit // Replay must enforce boundaries, page iteratively, and fail closed on oversized catch-up windows.
func (cm *connectionManager) replayMissedEvents(
	ctx context.Context,
	conn Connection,
	stream DeviceStream,
	cursor string,
) (string, int, error) {
	if cm.replayCli == nil {
		return cursor, 0, nil
	}

	boundaryCtx, cancel := context.WithTimeout(ctx, resumeReplayTimeout)
	defer cancel()

	boundary, err := cm.replayCli.LatestCursor(boundaryCtx, conn.Metadata().ProfileID, conn.Metadata().DeviceID)
	if err != nil {
		return "", 0, fmt.Errorf("failed to determine replay boundary: %w", err)
	}
	if boundary == "" || (cursor != "" && boundary <= cursor) {
		return cursor, 0, nil
	}

	lastDurableCursor := cursor
	replayedCount := 0
	nextCursor := cursor

	for {
		if replayedCount >= cm.resumeMaxEvents {
			return "", 0, connect.NewError(
				connect.CodeFailedPrecondition,
				"resume replay window exceeded; perform a full sync and reconnect",
			)
		}

		reqCtx, reqCancel := context.WithTimeout(ctx, resumeReplayTimeout)
		responses, listErr := cm.replayCli.ListAfterCursor(
			reqCtx,
			conn.Metadata().ProfileID,
			conn.Metadata().DeviceID,
			nextCursor,
			boundary,
			cm.resumeHistoryPageSize,
		)
		reqCancel()
		if listErr != nil {
			return "", 0, fmt.Errorf("failed to fetch replay responses: %w", listErr)
		}
		if len(responses) == 0 {
			break
		}

		for _, response := range responses {
			if response == nil || response.GetId() == "" {
				continue
			}
			if response.GetMessage() != nil {
				lastDurableCursor = response.GetId()
			}
			if sendErr := cm.sendStreamResponse(ctx, conn, stream, response, &lastDurableCursor); sendErr != nil {
				return "", 0, sendErr
			}
			replayedCount++
			nextCursor = response.GetId()
			if replayedCount >= cm.resumeMaxEvents && nextCursor < boundary {
				return "", 0, connect.NewError(
					connect.CodeFailedPrecondition,
					"resume replay window exceeded; perform a full sync and reconnect",
				)
			}
		}

		if nextCursor >= boundary || len(responses) < cm.resumeHistoryPageSize {
			break
		}
	}

	return lastDurableCursor, replayedCount, nil
}

func (cm *connectionManager) sendStreamResponse(
	ctx context.Context,
	conn Connection,
	stream DeviceStream,
	response *chatv1.StreamResponse,
	lastDurableCursor *string,
) error {
	if err := stream.Send(response); err != nil {
		return fmt.Errorf("%w: %w", ErrStreamSendFailed, err)
	}

	cm.touchConnection(ctx, conn, false)

	if lastDurableCursor != nil {
		nextCursor := *lastDurableCursor
		cursorAdvanced := false
		if response.GetMessage() != nil && response.GetId() != "" {
			nextCursor = response.GetId()
			cursorAdvanced = true
		}
		// Only persist when the durable cursor actually advances (skip ephemeral events).
		if !cursorAdvanced {
			return nil
		}
		if err := cm.persistResumeToken(
			ctx,
			conn.Metadata().ProfileID,
			conn.Metadata().DeviceID,
			response.GetId(),
			nextCursor,
		); err != nil {
			util.Log(ctx).WithError(err).WithFields(map[string]any{
				keyProfileID:  conn.Metadata().ProfileID,
				keyDeviceID:   conn.Metadata().DeviceID,
				"response_id": response.GetId(),
			}).Warn("failed to persist resume token state")
		}
		*lastDurableCursor = nextCursor
	}

	return nil
}

func (cm *connectionManager) persistResumeToken(
	ctx context.Context,
	profileID string,
	deviceID string,
	token string,
	cursor string,
) error {
	if token == "" || cm.resume == nil {
		return nil
	}

	if cursor == "" {
		cursor = emptyResumeCursorSentinel
	}

	// Write a single per-device latest-cursor key (overwritten on each message)
	// instead of a per-message key, collapsing millions of keys to one per device.
	ttl := cm.resumeTokenTTL()
	if err := cm.resume.Set(ctx, latestCursorKey(profileID, deviceID), cursor, ttl); err != nil {
		return err
	}

	// Also write the token-specific key so the client's presented token resolves.
	return cm.resume.Set(ctx, resumeTokenKey(profileID, deviceID, token), cursor, ttl)
}

func (cm *connectionManager) resumeTokenTTL() time.Duration {
	ttl := cm.metadataTTL() * cacheTTLMultiplier
	if ttl < minResumeTokenTTL {
		ttl = minResumeTokenTTL
	}
	return ttl
}

// lookupCachedCursor checks the cache for a resume cursor — first by token-specific key,
// then by the per-device latest-cursor key.
func (cm *connectionManager) lookupCachedCursor(
	ctx context.Context,
	profileID, deviceID, token string,
) (string, error) {
	// Try the token-specific key first.
	cursor, found, err := cm.resume.Get(ctx, resumeTokenKey(profileID, deviceID, token))
	if err != nil {
		return "", fmt.Errorf("resume token lookup failed: %w", err)
	}
	if found {
		if cursor == emptyResumeCursorSentinel {
			return "", nil
		}
		return cursor, nil
	}

	// Fall back to the per-device latest-cursor key.
	cursor, found, err = cm.resume.Get(ctx, latestCursorKey(profileID, deviceID))
	if err != nil {
		return "", fmt.Errorf("latest cursor lookup failed: %w", err)
	}
	if found {
		if cursor == emptyResumeCursorSentinel {
			return "", nil
		}
		return cursor, nil
	}

	return "", nil
}

func resumeTokenKey(profileID string, deviceID string, token string) string {
	return fmt.Sprintf("gateway:resume:%s:%s:%s", profileID, deviceID, token)
}

func latestCursorKey(profileID string, deviceID string) string {
	return fmt.Sprintf("gateway:resume:%s:%s:__latest__", profileID, deviceID)
}
