# Production Readiness Fixes Implementation Plan

> **Status (2026-12-03): implemented.** Every task below is on main:
> H1 `online_delivery.go` empty profile guard; H3 `dead_letter.go`
> `retryDelay` exponential backoff; C1 `notification_service.dart`
> `_navigateToChat`; H2 `pending_job_repository.dart` localId dedup; M1
> `database.dart` `MigrationStrategy.onUpgrade`; M2 `sync_engine.dart`
> `SyncConnectionState.authExpired`. Kept as the record of the audit fixes.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Fix all 7 production readiness issues identified in the audit: C1 (notification navigation), H1 (empty profile_id guard), H2 (pending job deduplication), H3 (retry backoff), M1 (Drift schema migration), M2 (sync engine auth dead state).

**Architecture:** Backend fixes are in Go (apps/default/); frontend fixes are in Flutter/Dart (ui/). Changes are isolated — each task can be committed independently. No cross-task dependencies except Task 6 depends on Task 5's PendingJobs schema column.

**Tech Stack:** Go 1.25+ (Frame, NATS queues), Flutter/Dart 3.9+ (Drift, Riverpod, GoRouter, Firebase Messaging)

---

### Task 1: H1 — Guard empty profile_id in HotPathDelivery (Backend)

**Problem:** `online_delivery.go:processDelivery` extracts profileID which can be empty for members added by contact without a profile. Empty profileID flows into device service search (returns garbage) and shard calculation (undefined behavior). `OfflineDelivery` already guards this at line 99 (`if targetID == ""`), but HotPathDelivery does not.

**Files:**
- Modify: `apps/default/service/queues/online_delivery.go:133-160`
- Create: `apps/default/service/queues/online_delivery_test.go` (if not exists, else modify)

- [x] **Step 1: Write the failing test**

Create test file `apps/default/service/queues/online_delivery_test.go`:

```go
package queues

import (
	"testing"

	eventsv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/events/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/stretchr/testify/assert"
)

func TestExtractProfileID_Empty(t *testing.T) {
	// Delivery with nil destination
	assert.Empty(t, extractProfileID(&eventsv1.Delivery{}))

	// Delivery with nil contact link
	assert.Empty(t, extractProfileID(&eventsv1.Delivery{
		Destination: &eventsv1.DeliveryDestination{},
	}))

	// Delivery with empty profile_id
	assert.Empty(t, extractProfileID(&eventsv1.Delivery{
		Destination: &eventsv1.DeliveryDestination{
			ContactLink: &commonv1.ContactLink{ProfileId: ""},
		},
	}))

	// Delivery with valid profile_id
	assert.Equal(t, "user123", extractProfileID(&eventsv1.Delivery{
		Destination: &eventsv1.DeliveryDestination{
			ContactLink: &commonv1.ContactLink{ProfileId: "user123"},
		},
	}))
}
```

- [x] **Step 2: Run test to verify it passes (these test existing behavior)**

Run: `cd /home/j/code/stawi.chat && go test ./apps/default/service/queues/ -run TestExtractProfileID -v`

- [x] **Step 3: Add early-exit guard in processDelivery**

In `apps/default/service/queues/online_delivery.go`, replace the `processDelivery` function (lines 133-160):

```go
func (dq *hotPathDeliveryQueueHandler) processDelivery(
	ctx context.Context,
	headers map[string]string,
	eventDelivery *eventsv1.Delivery,
) error {
	profileID := extractProfileID(eventDelivery)

	// Members added by contact (email/phone) without a platform profile have
	// an empty profileID.  We cannot resolve devices or route messages for
	// them online.  OfflineDelivery already handles this (line 99) — skip
	// the hot path so the message falls through to offline/notification
	// delivery instead of producing invalid shard keys or empty device
	// queries.
	if profileID == "" {
		util.Log(ctx).WithFields(map[string]any{
			"event_id": eventDelivery.GetEvent().GetEventId(),
			"room_id":  eventDelivery.GetEvent().GetRoomId(),
		}).Warn("empty profile_id in delivery, routing to offline delivery")

		chattel.DeliverySkippedEmptyProfileCounter.Add(ctx, 1)

		offlineDeliveryTopic, err := dq.getOfflineDeliveryTopic()
		if err != nil {
			return err
		}
		return offlineDeliveryTopic.Publish(ctx, eventDelivery, headers)
	}

	devices, err := dq.resolveDevicesForProfile(ctx, profileID)
	if err != nil {
		return RetryOrDeadLetter(ctx, dq.qMan, dq.dlp,
			dq.cfg.QueueDeviceEventDeliveryName, eventDelivery, headers, err)
	}

	replayEntries, err := dq.indexReplayEntries(ctx, eventDelivery, profileID, devices)
	if err != nil {
		return RetryOrDeadLetter(ctx, dq.qMan, dq.dlp,
			dq.cfg.QueueDeviceEventDeliveryName, eventDelivery, headers, err)
	}

	deliveryErrs := dq.deliverToDevices(ctx, eventDelivery, devices, replayEntries)
	if len(deliveryErrs) > 0 {
		return RetryOrDeadLetter(ctx, dq.qMan, dq.dlp,
			dq.cfg.QueueDeviceEventDeliveryName, eventDelivery, headers,
			errors.Join(deliveryErrs...))
	}

	return nil
}
```

- [x] **Step 4: Add the new telemetry counter**

In `pkg/telemetry/metrics.go`, add:

```go
var DeliverySkippedEmptyProfileCounter = must(meter.Int64Counter(
	"chat.delivery.skipped_empty_profile",
	metric.WithDescription("Deliveries skipped due to empty profile_id, routed to offline"),
))
```

- [x] **Step 5: Run tests**

Run: `cd /home/j/code/stawi.chat && go test ./apps/default/service/queues/ -v -count=1`
Expected: PASS

- [x] **Step 6: Commit**

```bash
git add apps/default/service/queues/online_delivery.go apps/default/service/queues/online_delivery_test.go pkg/telemetry/metrics.go
git commit -m "fix: guard empty profile_id in HotPathDelivery, route to offline

Members added by contact without a profile_id were causing empty
device queries and invalid shard keys. Now routes these deliveries
to offline delivery (push notification) instead, matching the guard
already present in OfflineDelivery."
```

---

### Task 2: H3 — Add exponential backoff to queue retry (Backend)

**Problem:** `dead_letter.go:RetryOrDeadLetter` republishes immediately on failure. Under sustained downstream failure, all 5 retries fire in <100ms, exhausting the budget before the issue resolves. The comment says "do not sleep inside the queue handler goroutine" — which is correct. Instead, we use a retry-delay header that the `Handle()` methods check before processing.

**Design:** Add a `HeaderRetryAfter` header containing an epoch-millis timestamp. When a handler receives a message with this header and the timestamp is in the future, it immediately republishes with the same header (effectively a polling nack). This avoids sleeping in handlers while providing backoff. The retry delay doubles each attempt: 500ms, 1s, 2s, 4s, 8s (capped).

**Files:**
- Modify: `pkg/chatutil/constants.go`
- Modify: `apps/default/service/queues/dead_letter.go`
- Modify: `apps/default/service/queues/online_delivery.go:101-131` (Handle method)
- Modify: `apps/default/service/queues/offline_delivery.go:48-66` (Handle method)

- [x] **Step 1: Add the retry-after header constant**

In `pkg/chatutil/constants.go`, add:

```go
// HeaderRetryAfter is the epoch-millis timestamp before which the message
// should not be processed.  Handlers that see a future value republish
// the message immediately so the queue infrastructure provides the delay.
HeaderRetryAfter = "retry_after"
```

- [x] **Step 2: Add backoff helper and update RetryOrDeadLetter**

In `apps/default/service/queues/dead_letter.go`, add these imports and modify:

Add import `"time"` and `"strconv"` if not present, and `"github.com/stawilabs/chat/pkg/chatutil"`.

Add backoff constants and function after the existing constants:

```go
const (
	// retryBaseDelayMs is the base delay for the first retry (500ms).
	retryBaseDelayMs = 500
	// retryMaxDelayMs caps the exponential backoff (8 seconds).
	retryMaxDelayMs = 8000
)

// retryDelay calculates the exponential backoff delay for a given retry count.
// Formula: min(baseDelay * 2^(retryCount-1), maxDelay).
func retryDelay(retryCount int32) time.Duration {
	delay := retryBaseDelayMs * (1 << max(0, retryCount-1))
	if delay > retryMaxDelayMs {
		delay = retryMaxDelayMs
	}
	return time.Duration(delay) * time.Millisecond
}
```

Replace the `RetryOrDeadLetter` function:

```go
// RetryOrDeadLetter increments the retry count and republishes the delivery
// with an exponential backoff delay header, or sends it to the dead-letter
// queue if max retries have been exceeded.
func RetryOrDeadLetter(
	ctx context.Context,
	qMan queue.Manager,
	dlp *DeadLetterPublisher,
	queueName string,
	delivery *eventsv1.Delivery,
	headers map[string]string,
	originalErr error,
) error {
	delivery.RetryCount++

	if dlp != nil && dlp.ShouldDeadLetter(delivery.GetRetryCount()) {
		return dlp.Publish(ctx, delivery, queueName, originalErr.Error(), headers)
	}

	// Set retry-after header so the handler will defer processing until
	// the backoff period has elapsed.  The handler checks this on receipt
	// and re-publishes if the time hasn't arrived yet — no sleeping in
	// goroutines.
	delay := retryDelay(delivery.GetRetryCount())
	retryAfter := time.Now().Add(delay).UnixMilli()
	headers[chatutil.HeaderRetryAfter] = strconv.FormatInt(retryAfter, 10)

	topic, err := qMan.GetPublisher(queueName)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("queue_name", queueName).
			Error("failed to get publisher for retry")
		return err
	}

	if pubErr := topic.Publish(ctx, delivery, headers); pubErr != nil {
		util.Log(ctx).WithError(pubErr).WithField("queue_name", queueName).
			Error("failed to republish for retry")
		return pubErr
	}

	chattel.DeliveryQueueRetriedCounter.Add(ctx, 1)
	util.Log(ctx).WithFields(map[string]any{
		"retry_count": delivery.GetRetryCount(),
		"queue_name":  queueName,
		"retry_after": retryAfter,
		"delay_ms":    delay.Milliseconds(),
	}).
		Debug("delivery republished for retry with backoff")
	return nil
}

// ShouldDeferRetry checks if a message has a retry-after header that is
// still in the future.  If so, the handler should republish and return nil
// to avoid busy-looping.
func ShouldDeferRetry(
	ctx context.Context,
	qMan queue.Manager,
	queueName string,
	payload any,
	headers map[string]string,
) (bool, error) {
	retryAfterStr, ok := headers[chatutil.HeaderRetryAfter]
	if !ok {
		return false, nil
	}
	retryAfter, err := strconv.ParseInt(retryAfterStr, 10, 64)
	if err != nil {
		return false, nil // Malformed header — process normally
	}
	if time.Now().UnixMilli() >= retryAfter {
		return false, nil // Backoff period elapsed — process normally
	}

	// Still waiting — republish so the queue provides the delay.
	topic, pubErr := qMan.GetPublisher(queueName)
	if pubErr != nil {
		return true, pubErr
	}
	if pubErr = topic.Publish(ctx, payload, headers); pubErr != nil {
		return true, pubErr
	}
	util.Log(ctx).WithField("retry_after", retryAfter).
		Debug("message deferred, retry-after still in future")
	return true, nil
}
```

- [x] **Step 3: Add backoff check to HotPathDelivery.Handle**

In `apps/default/service/queues/online_delivery.go`, add this check at the start of the `Handle` method, after the unmarshal and dead-letter check (after line 127):

```go
	// Check if this is a retried message that should be deferred
	if deferred, deferErr := ShouldDeferRetry(ctx, dq.qMan,
		dq.cfg.QueueDeviceEventDeliveryName, eventDelivery, headers); deferred {
		return deferErr
	}
```

- [x] **Step 4: Add backoff check to OfflineDelivery.Handle**

In `apps/default/service/queues/offline_delivery.go`, add the same check after the unmarshal and dead-letter check (after line 72):

```go
	// Check if this is a retried message that should be deferred
	if deferred, deferErr := ShouldDeferRetry(ctx, dq.qMan,
		dq.cfg.QueueOfflineEventDeliveryName, evtMsg, headers); deferred {
		return deferErr
	}
```

- [x] **Step 5: Run tests**

Run: `cd /home/j/code/stawi.chat && go test ./apps/default/service/queues/ -v -count=1`
Run: `cd /home/j/code/stawi.chat && go test ./... -count=1 -timeout 20m`
Expected: PASS

- [x] **Step 6: Commit**

```bash
git add pkg/chatutil/constants.go apps/default/service/queues/dead_letter.go apps/default/service/queues/online_delivery.go apps/default/service/queues/offline_delivery.go
git commit -m "fix: add exponential backoff to queue retry via retry-after header

RetryOrDeadLetter now sets a retry_after header with an epoch-millis
timestamp. Handlers check this on receipt and republish if the backoff
period hasn't elapsed. Delays: 500ms, 1s, 2s, 4s, 8s (capped).
This prevents retry budget exhaustion under sustained downstream failures
without sleeping inside queue handler goroutines."
```

---

### Task 3: C1 — Implement notification tap navigation (Frontend)

**Problem:** `notification_service.dart:_navigateToChat()` only logs. It does not actually navigate. The NotificationService is a Riverpod `Provider` that holds a `Ref` but has no access to `BuildContext` or the `GoRouter` instance.

**Design:** Add a `navigatorKey` to the GoRouter so we can navigate from outside the widget tree. The NotificationService reads the router from the provider container via its `Ref`. GoRouter supports `GoRouter.of(context)` but also exposes `go()` directly on the instance. Since the provider creates the GoRouter, the NotificationService can read it via `_ref.read(routerProvider)`.

**Files:**
- Modify: `ui/lib/features/notifications/notification_service.dart:370-380`

- [x] **Step 1: Implement _navigateToChat with router access**

In `ui/lib/features/notifications/notification_service.dart`, replace the `_navigateToChat` method (lines 369-380):

```dart
  /// Navigate to chat screen for a specific room
  void _navigateToChat(String roomId, String? roomName) {
    AppLogger.info(
      'Navigating to chat from notification',
      data: {'roomId': roomId, 'roomName': roomName},
    );

    try {
      final router = _ref.read(routerProvider);
      final encodedName = Uri.encodeComponent(roomName ?? 'Chat');
      router.go('/chat/$roomId?name=$encodedName');
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to navigate to chat from notification',
        error: e,
        stackTrace: stackTrace,
        data: {'roomId': roomId},
      );
    }
  }
```

Add the import at the top of the file:

```dart
import '../../app/router.dart';
```

- [x] **Step 2: Verify the import compiles**

Run: `cd /home/j/code/stawi.chat/ui && flutter analyze lib/features/notifications/notification_service.dart`
Expected: No errors

- [x] **Step 3: Commit**

```bash
cd /home/j/code/stawi.chat/ui
git add lib/features/notifications/notification_service.dart
git commit -m "fix: implement notification tap navigation to chat screen

_navigateToChat was a stub that only logged. Now reads the GoRouter
from the routerProvider via the Ref and calls router.go() to navigate
to the chat screen. Handles errors gracefully if router is not yet
available (e.g., app still initializing from terminated state)."
```

---

### Task 4: H2 — Add deduplication to pending job queue (Frontend)

**Problem:** `pending_job_repository.dart:addJob()` inserts without checking for duplicates. If `sendTextMessage()` is called twice rapidly (double-tap, widget rebuild), two separate jobs with different `localId`s are created, resulting in duplicate messages sent to the server. This is especially dangerous in a financial chat context (duplicate transactions).

**Design:** Add a deduplication window. For message-type jobs, use the `localId` from the payload as the deduplication key. If a pending job with the same `localId` already exists and was created within the last 30 seconds, return the existing job's ID instead of inserting a new one. This is the most reliable approach because `localId` is the canonical unique identifier for the message.

**Files:**
- Modify: `ui/lib/core/sync/pending_job_repository.dart:157-178`

- [x] **Step 1: Add deduplication to addJob**

In `ui/lib/core/sync/pending_job_repository.dart`, replace the `addJob` method (lines 157-178):

```dart
  /// Add a job with automatic priority assignment and deduplication.
  ///
  /// For message jobs (sendMessage, sendMediaMessage), deduplicates by
  /// localId within a 30-second window to prevent double-sends from
  /// rapid taps or widget rebuilds.
  Future<int> addJob(domain.JobType type, Map<String, dynamic> payload) async {
    final priority = _getJobPriority(type);
    final now = DateTime.now().millisecondsSinceEpoch;

    // Deduplicate message jobs by localId within a time window.
    // localId is the canonical unique identifier assigned by
    // MessageSendingService before the job is created.
    if (_isMessageJobType(type)) {
      final localId = payload['localId'] as String?;
      if (localId != null && localId.isNotEmpty) {
        final deduplicationCutoff = now - _deduplicationWindowMs;
        final existing = await (_database.select(_database.pendingJobs)
              ..where(
                (t) =>
                    t.status.equals('pending') &
                    t.type.isIn(_messageJobTypeNames) &
                    t.createdAt.isBiggerOrEqualValue(deduplicationCutoff),
              ))
            .get();

        for (final job in existing) {
          final jobPayload = _decodePayload(job.payload);
          if (jobPayload['localId'] == localId) {
            AppLogger.debug(
              'Duplicate job suppressed',
              data: {
                'existingJobId': job.id,
                'type': type.name,
                'localId': localId,
              },
            );
            return job.id;
          }
        }
      }
    }

    final id = await _database
        .into(_database.pendingJobs)
        .insert(
          PendingJobsCompanion.insert(
            type: type.name,
            payload: Value(jsonEncode(payload)),
            createdAt: Value(now),
            priority: Value(priority.value),
          ),
        );

    AppLogger.debug(
      'Job added to queue',
      data: {'jobId': id, 'type': type.name, 'priority': priority.name},
    );

    return id;
  }

  /// Whether the job type is a message send that should be deduplicated.
  static bool _isMessageJobType(domain.JobType type) =>
      type == domain.JobType.sendMessage ||
      type == domain.JobType.sendMediaMessage;

  static final _messageJobTypeNames = [
    domain.JobType.sendMessage.name,
    domain.JobType.sendMediaMessage.name,
  ];
```

Add the deduplication window constant alongside the existing constants (after line 106):

```dart
  static const _deduplicationWindowMs = 30 * 1000; // 30 seconds
```

- [x] **Step 2: Run tests**

Run: `cd /home/j/code/stawi.chat/ui && flutter test`
Expected: PASS

- [x] **Step 3: Commit**

```bash
cd /home/j/code/stawi.chat/ui
git add lib/core/sync/pending_job_repository.dart
git commit -m "fix: deduplicate pending jobs by localId to prevent double-sends

addJob now checks for existing pending message jobs with the same
localId within a 30-second window. If found, returns the existing
job ID instead of creating a duplicate. Prevents duplicate messages
from rapid taps or widget rebuilds, which is critical for financial
chat features (duplicate transactions)."
```

---

### Task 5: M1 — Add explicit Drift schema migration strategy (Frontend)

**Problem:** `database.dart` has `schemaVersion => 1` and an empty `onUpgrade` handler. Any non-additive schema change in a future release will crash the app, requiring users to clear app data and lose all local messages. Even additive changes need a migration bump.

**Design:** The current schema is already at version 1 and stable. The fix is to wire up the `onUpgrade` handler to use Drift's `stepByStep` migration pattern with a proper template, so that the NEXT developer who changes the schema can't accidentally skip a migration. We also bump the version to 2 to demonstrate the pattern and verify it works, adding a minor improvement: an index on `pending_jobs.status` for the deduplication query added in Task 4.

**Files:**
- Modify: `ui/lib/core/db/database.dart:930-942`

- [x] **Step 1: Add migration from version 1 to 2**

In `ui/lib/core/db/database.dart`, replace the schema version and migration (lines 930-942):

```dart
  @override
  int get schemaVersion => 2;

  @override
  MigrationStrategy get migration => MigrationStrategy(
    onCreate: (Migrator m) async {
      await _initializeSchema(m);
    },
    onUpgrade: (m, from, to) async {
      // Each version bump MUST have a corresponding migration block.
      // Use addColumn, createTable, createIndex — never drop+recreate.
      for (var target = from + 1; target <= to; target++) {
        switch (target) {
          case 2:
            // Add index on pending_jobs(status, type, created_at) for
            // job deduplication query performance (Task H2).
            await m.createIndex(
              Index(
                'idx_pending_jobs_dedup',
                'CREATE INDEX IF NOT EXISTS idx_pending_jobs_dedup '
                    'ON pending_jobs (status, type, created_at)',
              ),
            );
        }
      }
    },
    beforeOpen: (details) async {
      await customStatement('PRAGMA foreign_keys = ON');
    },
  );
```

- [x] **Step 2: Run tests**

Run: `cd /home/j/code/stawi.chat/ui && flutter test`
Expected: PASS

- [x] **Step 3: Commit**

```bash
cd /home/j/code/stawi.chat/ui
git add lib/core/db/database.dart
git commit -m "fix: add explicit Drift schema migration strategy (v1→v2)

Replaces the empty onUpgrade handler with a stepwise migration loop.
v2 adds an index on pending_jobs for job deduplication query performance.
Future schema changes now have a clear pattern to follow — each version
bump requires a corresponding case in the switch."
```

---

### Task 6: M2 — Surface auth dead state to UI (Frontend)

**Problem:** After 3 consecutive auth errors, the sync engine stops entirely (`_startDownloadLoop` returns) and emits `SyncConnectionState.disconnected`. But the UI has no way to distinguish "disconnected temporarily" from "auth permanently failed, user must re-login." The user sees stale data with no indication.

**Design:** Add a new `SyncConnectionState.authExpired` state. The sync engine emits this when `_authErrorCount > _maxAuthErrors` or when a `TokenRefreshPermanentError` is caught. The `RoomListScreen` (or any screen watching `connectionState`) can show a banner prompting re-login.

**Files:**
- Modify: `ui/lib/core/sync/sync_engine.dart` (SyncConnectionState enum + emission points)
- Modify: `ui/lib/features/rooms/ui/room_list_screen.dart` (add auth-expired banner)

- [x] **Step 1: Add authExpired state to SyncConnectionState**

In `ui/lib/core/sync/sync_engine.dart`, find the `SyncConnectionState` enum definition (search for `enum SyncConnectionState`) and add the new state:

```dart
enum SyncConnectionState {
  disconnected,
  connecting,
  connected,
  /// Token refresh permanently failed — user must re-authenticate.
  authExpired,
}
```

- [x] **Step 2: Emit authExpired in the download loop**

In `ui/lib/core/sync/sync_engine.dart`, in the `_startDownloadLoop` method, replace the two places where auth errors cause the loop to exit:

**First location** — max auth errors reached (around line 628-632):

Replace:
```dart
            AppLogger.error(
              'Max auth errors reached, stopping sync until re-login',
            );
            _connectionStateController.add(SyncConnectionState.disconnected);
```

With:
```dart
            AppLogger.error(
              'Max auth errors reached, stopping sync until re-login',
            );
            _connectionStateController.add(SyncConnectionState.authExpired);
```

**Second location** — permanent token refresh failure (around line 662-668):

Replace:
```dart
              AppLogger.error(
                'Permanent token refresh failure, stopping sync engine',
                data: {'error': e.message},
              );
              _connectionStateController.add(SyncConnectionState.disconnected);
```

With:
```dart
              AppLogger.error(
                'Permanent token refresh failure, stopping sync engine',
                data: {'error': e.message},
              );
              _connectionStateController.add(SyncConnectionState.authExpired);
```

- [x] **Step 3: Update currentConnectionState getter**

Find the `currentConnectionState` getter (around line 265) and update it:

Replace:
```dart
  SyncConnectionState get currentConnectionState => _isConnected
      ? SyncConnectionState.connected
      : SyncConnectionState.disconnected;
```

With:
```dart
  SyncConnectionState get currentConnectionState {
    if (_isConnected) return SyncConnectionState.connected;
    if (_authErrorCount > _maxAuthErrors) return SyncConnectionState.authExpired;
    return SyncConnectionState.disconnected;
  }
```

- [x] **Step 4: Add auth-expired banner to RoomListScreen**

In `ui/lib/features/rooms/ui/room_list_screen.dart`, find where the connection state is consumed (look for `connectionStateProvider` or the connection status indicator) and add a banner for the `authExpired` state.

Add at the top of the build method's body (inside the Scaffold, above the room list), a Consumer that watches `connectionStateProvider`:

```dart
// Auth expired banner
final connectionAsync = ref.watch(connectionStateProvider);
final connectionState = connectionAsync.valueOrNull;
if (connectionState == SyncConnectionState.authExpired) ...[
  MaterialBanner(
    content: const Text('Your session has expired. Please sign in again.'),
    leading: const Icon(Icons.warning_amber_rounded, color: Colors.orange),
    actions: [
      TextButton(
        onPressed: () {
          ref.read(authRepositoryProvider).logout();
        },
        child: const Text('Sign In'),
      ),
    ],
  ),
],
```

The exact placement depends on the screen's existing layout. Insert it where connection status indicators already exist, or as the first child of the Column/ListView.

- [x] **Step 5: Run tests and verify**

Run: `cd /home/j/code/stawi.chat/ui && flutter analyze`
Run: `cd /home/j/code/stawi.chat/ui && flutter test`
Expected: PASS

- [x] **Step 6: Commit**

```bash
cd /home/j/code/stawi.chat/ui
git add lib/core/sync/sync_engine.dart lib/features/rooms/ui/room_list_screen.dart
git commit -m "fix: surface auth-expired state to UI with re-login banner

Adds SyncConnectionState.authExpired emitted when token refresh
permanently fails or max auth errors are reached. RoomListScreen
shows a MaterialBanner prompting re-login instead of silently
displaying stale data."
```

---

### Task 7: Verification — Full test suite

- [x] **Step 1: Run backend tests**

```bash
cd /home/j/code/stawi.chat && go test ./... -count=1 -timeout 20m
```

Expected: All tests pass

- [x] **Step 2: Run frontend tests**

```bash
cd /home/j/code/stawi.chat/ui && flutter analyze && flutter test
```

Expected: No analysis errors, all tests pass

- [x] **Step 3: Run frontend build**

```bash
cd /home/j/code/stawi.chat/ui && flutter build apk --debug
```

Expected: Build succeeds
