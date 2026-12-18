import 'dart:async';

import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../core/logging/app_logger.dart';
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

  final Map<String, Future<void>> _inFlight = {};
  final Map<String, DateTime> _lastFetch = {};
  final Map<String, DateTime> _removedAt = {};
  Future<void>? _botScan;

  /// Completes when no refresh is under way.
  Future<void> whenIdle() async {
    while (_inFlight.isNotEmpty || _botScan != null) {
      await Future.wait([..._inFlight.values, ?_botScan]);
    }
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

  /// Fetches [roomId] if it is unknown or has no type. Errors are logged,
  /// never thrown.
  Future<void> refreshRoom(String roomId) {
    final running = _inFlight[roomId];
    if (running != null) return running;
    final last = _lastFetch[roomId];
    if (last != null && DateTime.now().difference(last) < minInterval) {
      return Future.value();
    }
    return _inFlight[roomId] = _refreshRoom(roomId).whenComplete(() {
      _lastFetch[roomId] = DateTime.now();
      _inFlight.remove(roomId);
    });
  }

  Future<void> _refreshRoom(String roomId) async {
    try {
      final local = await rooms.getRoomById(roomId);
      if (local != null && (local.type.isNotEmpty || _gone(local))) return;

      final startedAt = DateTime.now();
      final response = await getRoom(pb.GetRoomRequest(roomId: roomId));
      if (response.hasError() || !response.hasRoom()) return;
      await _store(response.room, startedAt);
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Room refresh failed',
        error: e,
        stackTrace: stackTrace,
        data: {'roomId': roomId},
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
      await for (final page in fetchRooms(pb.SearchRoomsRequest(query: ''))) {
        for (final room in page.data) {
          if (room.type != pb.RoomType.ROOM_TYPE_BOT) continue;
          try {
            final local = await rooms.getRoomById(room.id);
            final members = await subscriptions.getMembersForRoom(room.id);
            if (local != null &&
                _gone(local) &&
                (ownedBy == null ||
                    !members.any((m) => m.profileId == ownedBy))) {
              continue;
            }
            final whole =
                local != null &&
                local.type.isNotEmpty &&
                members.isNotEmpty &&
                members.every((m) => m.profileId != null);
            if (whole) continue;
            await _store(room, startedAt);
          } catch (e, stackTrace) {
            AppLogger.warning(
              'Bot room refresh failed',
              error: e,
              stackTrace: stackTrace,
              data: {'roomId': room.id},
            );
          }
        }
      }
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Bot room scan failed',
        error: e,
        stackTrace: stackTrace,
      );
    }
  }

  bool _gone(domain.Room room) =>
      room.metadata?['left'] == true || room.metadata?['deleted'] == true;

  /// Stores a fetched room whole: the room first, then its members, so the
  /// room never shows without a name.
  Future<void> _store(pb.Room room, DateTime startedAt) async {
    final type = roomTypeFromWire(room.type);
    final members = await fetchMembers(
      pb.SearchRoomSubscriptionsRequest(roomId: room.id),
    );
    final local = await rooms.getRoomById(room.id);
    if (local == null) {
      await rooms.insertRoom(
        domain.Room(id: room.id, name: room.name, type: type),
      );
    } else {
      await rooms.completeStubRoom(id: room.id, type: type, name: room.name);
    }
    for (final member in members.members) {
      final removed = _removedAt[member.id];
      if (removed != null && !removed.isBefore(startedAt)) continue;
      await subscriptions.createSubscription(
        id: member.id,
        roomId: room.id,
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
