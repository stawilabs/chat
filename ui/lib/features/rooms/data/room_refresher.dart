import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../core/logging/app_logger.dart';
import '../../../core/networking/client.dart';
import '../../../core/sync/room_type_wire.dart';
import 'room_repository.dart';
import 'room_service.dart' show roomRepositoryProvider;
import 'room_subscription_repository.dart';
import 'room_subscription_service.dart' show roomSubscriptionRepositoryProvider;

/// Completes rooms the device knows only in part.
///
/// A room the server creates while the app runs reaches the device as an
/// event or an announcement of its members: a stub row with no type, and
/// members known by subscription id only. This fetches such rooms (type,
/// name, members) from the server and fills the stored rows in, never
/// overwriting what is already known with an empty value.
class RoomRefresher {
  RoomRefresher({
    required this.rooms,
    required this.subscriptions,
    required this.fetchRooms,
    required this.fetchMembers,
    this.minInterval = const Duration(seconds: 3),
  });

  final RoomRepository rooms;
  final RoomSubscriptionRepository subscriptions;
  final Stream<pb.SearchRoomsResponse> Function(pb.SearchRoomsRequest)
  fetchRooms;
  final Future<pb.SearchRoomSubscriptionsResponse> Function(
    pb.SearchRoomSubscriptionsRequest,
  )
  fetchMembers;

  /// Unforced refreshes closer together than this are skipped.
  final Duration minInterval;

  Future<void>? _running;
  DateTime? _lastRun;

  /// Completes when no refresh is under way.
  Future<void> whenIdle() async {
    while (_running != null) {
      await _running;
    }
  }

  /// Refreshes the incomplete rooms, if there are any. Errors are logged,
  /// never thrown: a refresh is best effort.
  Future<void> refresh({bool force = false}) {
    final running = _running;
    if (running != null) return running;
    final last = _lastRun;
    if (!force &&
        last != null &&
        DateTime.now().difference(last) < minInterval) {
      return Future.value();
    }
    return _running = _run().whenComplete(() {
      _lastRun = DateTime.now();
      _running = null;
    });
  }

  Future<void> _run() async {
    try {
      final incomplete = await _incompleteRoomIds();
      if (incomplete.isEmpty) return;

      await for (final page in fetchRooms(pb.SearchRoomsRequest(query: ''))) {
        for (final room in page.data) {
          if (!incomplete.contains(room.id)) continue;
          await rooms.completeStubRoom(
            id: room.id,
            type: roomTypeFromWire(room.type),
            name: room.name,
          );
        }
      }

      for (final roomId in incomplete) {
        await _syncMembers(roomId);
      }
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Room refresh failed',
        error: e,
        stackTrace: stackTrace,
      );
    }
  }

  /// Rooms with no type, no members, or a member known by id only.
  Future<Set<String>> _incompleteRoomIds() async {
    final ids = <String>{};
    for (final room in await rooms.getAllRooms()) {
      if (room.type.isEmpty) {
        ids.add(room.id);
        continue;
      }
      final members = await subscriptions.getMembersForRoom(room.id);
      if (members.isEmpty || members.any((m) => m.profileId == null)) {
        ids.add(room.id);
      }
    }
    return ids;
  }

  Future<void> _syncMembers(String roomId) async {
    final response = await fetchMembers(
      pb.SearchRoomSubscriptionsRequest(roomId: roomId),
    );
    for (final member in response.members) {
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

/// The app's [RoomRefresher], talking to chat.
final roomRefresherProvider = FutureProvider<RoomRefresher>((ref) async {
  final chat = await ref.watch(chatServiceClientProvider.future);
  return RoomRefresher(
    rooms: ref.watch(roomRepositoryProvider),
    subscriptions: ref.watch(roomSubscriptionRepositoryProvider),
    fetchRooms: chat.searchRooms,
    fetchMembers: chat.searchRoomSubscriptions,
  );
});
