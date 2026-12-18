import 'dart:async';
import 'dart:convert';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_timezone/flutter_timezone.dart';

import '../../core/logging/app_logger.dart';
import '../../core/networking/api_config.dart';
import '../rooms/data/room_repository.dart';
import '../rooms/data/room_service.dart';
import '../rooms/data/room_subscription_repository.dart';
import '../rooms/data/room_subscription_service.dart';

typedef OverdoSend = Future<ApiResponse> Function(
  String path, {
  String method,
  Map<String, String>? headers,
  Object? body,
  Duration? timeout,
});

/// The person's private conversation with the Overdo goal coach.
///
/// The room is a `bot` room owned by the Overdo service profile
/// ([botProfileId]); it is matched by that owner, never by its name, so
/// another service's room called "Overdo" is never opened.
class OverdoEntry {
  OverdoEntry({
    required this.botProfileId,
    required this.apiBase,
    required this.rooms,
    required this.subscriptions,
    required this.send,
    required this.timezone,
    required this.open,
    required this.notify,
    this.timeout = const Duration(seconds: 15),
    this.pollEvery = const Duration(milliseconds: 500),
  });

  final String botProfileId;
  final String apiBase;
  final RoomRepository rooms;
  final RoomSubscriptionRepository subscriptions;
  final OverdoSend send;
  final Future<String> Function() timezone;
  final Future<void> Function(String roomId, String name) open;
  final void Function(String message) notify;
  final Duration timeout;
  final Duration pollEvery;

  /// Opens the Overdo room, starting the conversation first when the person
  /// has none yet.
  Future<void> openOverdo() async {
    final existing = await _findRoom();
    if (existing != null) {
      await open(existing.id, existing.name);
      return;
    }

    notify('Starting Overdo…');
    final status = await _start();
    if (status == 404) {
      notify("Overdo isn't available yet. Please check back soon.");
      return;
    }
    if (status == null || status < 200 || status >= 300) {
      notify("Couldn't reach Overdo. Check your connection and try again.");
      return;
    }

    // The room reaches the device through sync; wait for it.
    final deadline = DateTime.now().add(timeout);
    while (DateTime.now().isBefore(deadline)) {
      final room = await _findRoom();
      if (room != null) {
        await open(room.id, room.name);
        return;
      }
      await Future<void>.delayed(pollEvery);
    }
    notify('Overdo is taking a moment — it will appear in your chats.');
  }

  /// The start call's HTTP status, or null when it could not be made.
  Future<int?> _start() async {
    try {
      final response = await send(
        '$apiBase/api/v1/conversations/start',
        method: 'POST',
        headers: const {'Content-Type': 'application/json'},
        body: jsonEncode({'timezone': await timezone(), 'channel': 'chat'}),
        timeout: const Duration(seconds: 15),
      );
      return response.status;
    } catch (e) {
      AppLogger.warning('Overdo start failed', data: {'error': e.toString()});
      return null;
    }
  }

  Future<({String id, String name})?> _findRoom() async {
    for (final room in await rooms.getAllRooms()) {
      if (room.type != 'bot') continue;
      final members = await subscriptions.getMembersForRoom(room.id);
      if (members.any((m) => m.profileId == botProfileId)) {
        return (id: room.id, name: room.name);
      }
    }
    return null;
  }
}

/// Whether this build offers Overdo (its service profile is configured).
bool get overdoEnabled => ApiConfig.overdoBotProfileId.isNotEmpty;

/// Builds an [OverdoEntry] wired to the app; [open] and [notify] are the
/// screen's navigation and message hooks.
OverdoEntry buildOverdoEntry(
  WidgetRef ref, {
  required Future<void> Function(String roomId, String name) open,
  required void Function(String message) notify,
}) {
  final runtime = ref.read(authRuntimeProvider);
  return OverdoEntry(
    botProfileId: ApiConfig.overdoBotProfileId,
    apiBase: ApiConfig.overdoApiUrl,
    rooms: ref.read(roomRepositoryProvider),
    subscriptions: ref.read(roomSubscriptionRepositoryProvider),
    send: runtime.send,
    timezone: () async => (await FlutterTimezone.getLocalTimezone()).identifier,
    open: open,
    notify: notify,
  );
}
