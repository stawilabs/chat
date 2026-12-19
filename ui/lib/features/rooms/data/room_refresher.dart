import 'dart:async';

import 'package:connectrpc/connect.dart' as connect;
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../core/logging/app_logger.dart';
import '../../../core/sync/room_details_wire.dart';
import '../../../core/sync/room_type_wire.dart';
import '../domain/room.dart' as domain;
import 'room_repository.dart';
import 'room_subscription_repository.dart';

/// Completes a room the server created while the app runs.
///
/// Such a room reaches the device as an announcement of its members or as a
/// message, before anything is known about the room itself. This fetches the
/// room (type, name) and its members and stores them, so the chat list only
/// ever shows the room once it is whole. It acts only on the room it is
/// asked about, and only while that room is unknown or has no type: rooms
/// that are complete are never touched, and a room the person deleted or
/// left is never brought back.
class RoomRefresher {
  RoomRefresher({
    required this.rooms,
    required this.subscriptions,
    required this.getRoom,
    required this.fetchRooms,
    required this.fetchMembers,
    this.minInterval = const Duration(seconds: 3),
    this.retryDelays = const [
      Duration(seconds: 2),
      Duration(seconds: 10),
      Duration(seconds: 30),
      Duration(seconds: 90),
    ],
    this.showAfterFailures = 3,
    this.sweepInterval = const Duration(seconds: 30),
    this.sweepConcurrency = 4,
  });

  final RoomRepository rooms;
  final RoomSubscriptionRepository subscriptions;
  final Future<pb.GetRoomResponse> Function(pb.GetRoomRequest) getRoom;
  final Stream<pb.SearchRoomsResponse> Function(pb.SearchRoomsRequest)
  fetchRooms;
  final Future<pb.SearchRoomSubscriptionsResponse> Function(
    pb.SearchRoomSubscriptionsRequest,
  )
  fetchMembers;

  /// The same room is not fetched again sooner than this.
  final Duration minInterval;

  /// A failed fetch is retried after each of these delays, then left until
  /// the next reconnect. Bounded, and cancelled by [dispose].
  final List<Duration> retryDelays;

  /// A room holding messages that failed this many times is listed anyway.
  final int showAfterFailures;

  /// [refreshTypeless] runs at most this often.
  final Duration sweepInterval;

  /// How many rooms [refreshTypeless] fetches at once.
  final int sweepConcurrency;

  final Map<String, Future<void>> _inFlight = {};
  final Map<String, DateTime> _lastFetch = {};
  final Map<String, DateTime> _removedAt = {};
  Future<void>? _botScan;
  Future<void>? _sweep;
  DateTime? _lastSweep;
  bool _disposed = false;

  /// Failed attempts per room, and the retry timer waiting for each.
  final Map<String, int> _failures = {};
  final Map<String, Timer> _retryTimers = {};

  /// Rooms stored without their members, whose members are still owed.
  final Set<String> _membersOwed = {};

  /// Completes when no refresh is under way (and, with [includeRetries], no
  /// retry is waiting either).
  Future<void> whenIdle({bool includeRetries = false}) async {
    while (_inFlight.isNotEmpty ||
        _details.isNotEmpty ||
        _botScan != null ||
        _sweep != null ||
        (includeRetries && _retryTimers.isNotEmpty)) {
      await Future.wait([
        ..._inFlight.values,
        ..._details.values,
        ?_botScan,
        ?_sweep,
      ]);
      if (includeRetries && _retryTimers.isNotEmpty) {
        await Future<void>.delayed(const Duration(milliseconds: 1));
      }
    }
  }

  /// Cancels every pending retry and stops further requests (sign-out).
  void dispose() {
    _disposed = true;
    for (final timer in _retryTimers.values) {
      timer.cancel();
    }
    _retryTimers.clear();
  }

  /// Subscriptions removed just now, so a response that was already on its
  /// way does not bring them back.
  void noteRemoved(Iterable<String> subscriptionIds) {
    final now = DateTime.now();
    _removedAt.removeWhere(
      (_, at) => now.difference(at) > const Duration(minutes: 5),
    );
    for (final id in subscriptionIds) {
      _removedAt[id] = now;
    }
  }

  /// Fetches [roomId] if it is unknown or has no type, or if its members are
  /// still owed. Errors are logged, never thrown. A failed fetch is retried
  /// after growing delays when [retry] is set, up to [retryDelays] times.
  Future<void> refreshRoom(String roomId, {bool retry = true}) {
    if (_disposed) return Future.value();
    final running = _inFlight[roomId];
    if (running != null) return running;
    // A retry is already waiting for this room: it will do the fetching.
    if (_retryTimers.containsKey(roomId)) return Future.value();
    final last = _lastFetch[roomId];
    if (last != null && DateTime.now().difference(last) < minInterval) {
      return Future.value();
    }
    return _inFlight[roomId] = _refreshRoom(roomId, retry).whenComplete(() {
      _inFlight.remove(roomId);
    });
  }

  Future<void> _refreshRoom(String roomId, bool retry) async {
    var ok = false;
    try {
      ok = await _fetch(roomId);
    } on connect.ConnectException catch (e) {
      // The server's "not found" arrives as a thrown error, and is final.
      if (e.code == connect.Code.notFound) {
        ok = true;
      } else {
        AppLogger.warning(
          'Room refresh failed',
          error: e,
          data: {'roomId': roomId},
        );
      }
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Room refresh failed',
        error: e,
        stackTrace: stackTrace,
        data: {'roomId': roomId},
      );
    }
    if (_disposed) return;
    if (ok) {
      // Only an attempt that worked holds off the next one: a failed fetch
      // must stay free to be retried.
      _lastFetch[roomId] = DateTime.now();
      _failures.remove(roomId);
      _retryTimers.remove(roomId)?.cancel();
      return;
    }
    final failures = (_failures[roomId] ?? 0) + 1;
    _failures[roomId] = failures;
    if (failures >= showAfterFailures) {
      try {
        await rooms.markFetchFailed(roomId);
      } catch (e) {
        AppLogger.warning(
          'Could not mark room as unfetched',
          error: e,
          data: {'roomId': roomId},
        );
      }
    }
    if (retry && failures <= retryDelays.length && !_disposed) {
      _retryTimers[roomId]?.cancel();
      _retryTimers[roomId] = Timer(retryDelays[failures - 1], () {
        _retryTimers.remove(roomId);
        unawaited(refreshRoom(roomId));
      });
    }
  }

  final Map<String, Future<void>> _details = {};
  final Set<String> _detailsDue = {};
  final Set<String> _rolesDue = {};

  /// Fetches the current name, photo and settings of a group the device
  /// already holds. The announcement of a change is only the reason to look:
  /// old ones come back while scrolling through history, and must not undo
  /// newer changes. Announcements during a fetch lead to one more. With
  /// [roles] the members' roles are fetched too.
  Future<void> refreshDetails(String roomId, {bool roles = false}) {
    _detailsDue.add(roomId);
    if (roles) _rolesDue.add(roomId);
    return _details[roomId] ??= _refreshDetails(roomId);
  }

  Future<void> _refreshDetails(String roomId) async {
    var failures = 0;
    while (!_disposed && _detailsDue.remove(roomId)) {
      final roles = _rolesDue.remove(roomId);
      try {
        final local = await rooms.getRoomById(roomId);
        if (local == null || local.type == 'direct' || _gone(local)) continue;
        final response = await getRoom(pb.GetRoomRequest(roomId: roomId));
        if (!response.hasRoom()) continue;
        final room = response.room;
        if (room.name.isNotEmpty) await rooms.updateRoomName(roomId, room.name);
        await rooms.updateRoomMetadata(roomId, roomDetailsFromWire(room));
        if (!roles) continue;
        final members = await fetchMembers(
          pb.SearchRoomSubscriptionsRequest(roomId: roomId),
        );
        for (final member in members.members) {
          if (member.roles.isEmpty) continue;
          await subscriptions.updateMemberRole(
            id: member.id,
            newRole: member.roles.first,
          );
        }
      } catch (e) {
        AppLogger.warning(
          'Room details refresh failed',
          error: e,
          data: {'roomId': roomId},
        );
        if (failures == retryDelays.length) continue;
        await Future<void>.delayed(retryDelays[failures++]);
        _detailsDue.add(roomId);
        if (roles) _rolesDue.add(roomId);
      }
    }
    _details.remove(roomId);
  }

  /// Returns true when the room needs nothing more or was completed, false
  /// when a request failed and it should be tried again.
  Future<bool> _fetch(String roomId) async {
    final local = await rooms.getRoomById(roomId);
    final owed = _membersOwed.contains(roomId);
    if (local != null && (local.type.isNotEmpty || _gone(local)) && !owed) {
      return true;
    }
    if (local != null && _gone(local)) return true;

    final startedAt = DateTime.now();
    if (owed && local != null && local.type.isNotEmpty) {
      // The room is stored; only its members are missing.
      final members = await fetchMembers(
        pb.SearchRoomSubscriptionsRequest(roomId: roomId),
      );
      await _storeMembers(roomId, members, startedAt);
      _membersOwed.remove(roomId);
      return true;
    }

    final response = await getRoom(pb.GetRoomRequest(roomId: roomId));
    // A room the server does not know (not found) is not a failure to retry.
    if (response.hasError() && response.error.code == _notFound) return true;
    if (response.hasError() || !response.hasRoom()) return false;
    return _store(response.room, startedAt, allowGone: false);
  }

  /// Fetches, by id, every room that is still without a type (a stub), a few
  /// at a time and at most once per [sweepInterval]. Called when the sync
  /// stream connects: at startup, and again after each reconnect. A failure
  /// here does not schedule retries of its own; the next connect tries again.
  Future<void> refreshTypeless() {
    if (_disposed) return Future.value();
    final running = _sweep;
    if (running != null) return running;
    final last = _lastSweep;
    if (last != null && DateTime.now().difference(last) < sweepInterval) {
      return Future.value();
    }
    _lastSweep = DateTime.now();
    return _sweep = _sweepTypeless().whenComplete(() => _sweep = null);
  }

  Future<void> _sweepTypeless() async {
    try {
      final ids = (await rooms.getTypelessRoomIds())
          .where((id) => !_retryTimers.containsKey(id))
          .toList();
      var next = 0;
      Future<void> worker() async {
        while (next < ids.length && !_disposed) {
          await refreshRoom(ids[next++], retry: false);
        }
      }

      await Future.wait([for (var i = 0; i < sweepConcurrency; i++) worker()]);
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Typeless room sweep failed',
        error: e,
        stackTrace: stackTrace,
      );
    }
  }

  /// Completes the person's bot rooms the device does not hold whole, for
  /// the case where the announcement was missed. Only the Overdo entry calls
  /// this, so unlike [refreshRoom] it also completes a room the person left
  /// or deleted (they may be returning to it). Ordinary rooms are not looked
  /// at.
  ///
  /// A room the person left or deleted is completed only when [ownedBy]
  /// (the Overdo service's profile) is known to be a member of it.
  Future<void> refreshBotRooms({String? ownedBy}) =>
      _botScan ??= _scanBotRooms(ownedBy).whenComplete(() => _botScan = null);

  Future<void> _scanBotRooms(String? ownedBy) async {
    try {
      final startedAt = DateTime.now();
      String? cursor;
      for (var pageNo = 0; pageNo < _maxScanPages; pageNo++) {
        String? next;
        var seen = 0;
        final request = pb.SearchRoomsRequest(
          query: '',
          cursor: pb.PageCursor(limit: _scanPageSize, page: cursor),
        );
        await for (final page in fetchRooms(request)) {
          seen += page.data.length;
          if (page.nextCursor.isNotEmpty) next = page.nextCursor;
          for (final room in page.data) {
            await _scanBotRoom(room, ownedBy, startedAt);
          }
        }
        // Stop at the last page, or if the server stops moving on.
        if (seen == 0 || next == null || next == cursor) break;
        cursor = next;
      }
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Bot room scan failed',
        error: e,
        stackTrace: stackTrace,
      );
    }
  }

  static const _notFound = 5;

  /// The scan reads at most this many pages of this many rooms.
  static const _maxScanPages = 20;
  static const _scanPageSize = 50;

  Future<void> _scanBotRoom(
    pb.Room room,
    String? ownedBy,
    DateTime startedAt,
  ) async {
    if (room.type != pb.RoomType.ROOM_TYPE_BOT) return;
    try {
      final local = await rooms.getRoomById(room.id);
      final members = await subscriptions.getMembersForRoom(room.id);
      if (local != null &&
          _gone(local) &&
          (ownedBy == null || !members.any((m) => m.profileId == ownedBy))) {
        return;
      }
      final whole =
          local != null &&
          local.type.isNotEmpty &&
          members.isNotEmpty &&
          members.every((m) => m.profileId != null);
      if (whole) return;
      await _store(room, startedAt, allowGone: true);
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Bot room refresh failed',
        error: e,
        stackTrace: stackTrace,
        data: {'roomId': room.id},
      );
    }
  }

  bool _gone(domain.Room room) =>
      room.metadata?['left'] == true || room.metadata?['deleted'] == true;

  /// Stores a fetched room, then its members. Returns false when the members
  /// could not be fetched. An ordinary room is stored anyway, since its type
  /// and name are known from the room itself, and its members stay owed; a
  /// bot room is only recognised through its members, so it is not stored
  /// until they arrive.
  Future<bool> _store(
    pb.Room room,
    DateTime startedAt, {
    required bool allowGone,
  }) async {
    final type = roomTypeFromWire(room.type);
    pb.SearchRoomSubscriptionsResponse? members;
    try {
      members = await fetchMembers(
        pb.SearchRoomSubscriptionsRequest(roomId: room.id),
      );
    } catch (e, stackTrace) {
      if (room.type == pb.RoomType.ROOM_TYPE_BOT) rethrow;
      AppLogger.warning(
        'Room members fetch failed; storing the room without them',
        error: e,
        stackTrace: stackTrace,
        data: {'roomId': room.id},
      );
    }
    final local = await rooms.getRoomById(room.id);
    // The person may have left or deleted the room while the requests were
    // under way; only the Overdo entry (allowGone) brings such a room back.
    if (!allowGone && local != null && _gone(local)) return true;
    if (local == null) {
      await rooms.insertRoom(
        domain.Room(
          id: room.id,
          name: room.name,
          type: type,
          metadata: roomDetailsFromWire(room),
        ),
      );
    } else {
      await rooms.completeStubRoom(id: room.id, type: type, name: room.name);
      await rooms.updateRoomMetadata(room.id, roomDetailsFromWire(room));
    }
    if (members == null) {
      _membersOwed.add(room.id);
      return false;
    }
    _membersOwed.remove(room.id);
    await _storeMembers(room.id, members, startedAt);
    return true;
  }

  Future<void> _storeMembers(
    String roomId,
    pb.SearchRoomSubscriptionsResponse members,
    DateTime startedAt,
  ) async {
    for (final member in members.members) {
      final removed = _removedAt[member.id];
      if (removed != null && !removed.isBefore(startedAt)) continue;
      await subscriptions.createSubscription(
        id: member.id,
        roomId: roomId,
        profileId: member.hasMember() && member.member.hasProfileId()
            ? member.member.profileId
            : null,
        contactId: member.hasMember() && member.member.hasContactId()
            ? member.member.contactId
            : null,
        role: member.roles.isNotEmpty ? member.roles.first : null,
      );
    }
  }
}
