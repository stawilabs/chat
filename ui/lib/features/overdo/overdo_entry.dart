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
    this.refresh = _noRefresh,
    this.isCancelled = _never,
    this.timeout = const Duration(seconds: 15),
    this.pollEvery = const Duration(milliseconds: 500),
    this.refreshEvery = const Duration(seconds: 3),
  });

  static Future<void> _noRefresh() async {}
  static bool _never() => false;

  final String botProfileId;
  final String apiBase;
  final RoomRepository rooms;
  final RoomSubscriptionRepository subscriptions;
  final OverdoSend send;
  final Future<String> Function() timezone;
  final Future<void> Function(String roomId, String name) open;
  final void Function(String message) notify;

  /// Completes rooms sync delivered in part (type, members).
  final Future<void> Function() refresh;

  /// True once the screen that asked is gone.
  final bool Function() isCancelled;
  final Duration timeout;
  final Duration pollEvery;
  final Duration refreshEvery;

  /// Opens the Overdo room, starting the conversation first when the person
  /// has none yet. Stops quietly once [isCancelled] says the screen is gone.
  Future<void> openOverdo() async {
    final existing = await _findAfterRefresh();
    if (isCancelled()) return;
    if (existing != null) {
      await open(existing.id, existing.name);
      return;
    }

    notify('Starting Overdo…');
    final status = await _start();
    if (isCancelled()) return;
    final failure = _failureMessage(status);
    if (failure != null) {
      notify(failure);
      return;
    }

    // The room reaches the device through sync; keep completing what sync
    // delivered in part while waiting for it.
    final deadline = DateTime.now().add(timeout);
    var nextRefresh = DateTime.now();
    while (DateTime.now().isBefore(deadline)) {
      if (!DateTime.now().isBefore(nextRefresh)) {
        await refresh();
        nextRefresh = DateTime.now().add(refreshEvery);
      }
      final room = await _findRoom();
      if (isCancelled()) return;
      if (room != null) {
        await open(room.id, room.name);
        return;
      }
      await Future<void>.delayed(pollEvery);
      if (isCancelled()) return;
    }
    notify('Overdo is taking a moment — it will appear in your chats.');
  }

  /// What to tell the person about a start call's [status] (null: it was
  /// not made), or null when it succeeded.
  String? _failureMessage(int? status) {
    if (status == null) {
      return "Couldn't reach Overdo. Check your connection and try again.";
    }
    if (status >= 200 && status < 300) return null;
    if (status == 401 || status == 403) {
      // Tokens issued before Overdo existed lack its audience, and a refresh
      // cannot add one: only a fresh sign-in does.
      return 'Please sign out and back in to use Overdo.';
    }
    if (status == 404) {
      return "Overdo isn't available yet. Please check back soon.";
    }
    if (status == 429 || status >= 500) {
      return 'Overdo is having trouble right now. Try again in a minute.';
    }
    return "Couldn't start Overdo. Try again in a minute.";
  }

  Future<({String id, String name})?> _findAfterRefresh() async {
    final room = await _findRoom();
    if (room != null) return room;
    // A room stored in part (after a restart, say) is completed first.
    await refresh();
    return _findRoom();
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
  required bool Function() isCancelled,
  required Future<void> Function() refresh,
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
    refresh: refresh,
    isCancelled: isCancelled,
  );
}
