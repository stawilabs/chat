import 'dart:async';
import 'dart:convert';
import 'dart:io' show SocketException;

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_timezone/flutter_timezone.dart';

import '../../core/logging/app_logger.dart';
import '../../core/networking/api_config.dart';
import '../../core/sync/pending_job_repository.dart';
import '../../core/sync/sync_engine.dart';
import '../rooms/data/room_refresher.dart';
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
    required this.jobs,
    required this.send,
    required this.timezone,
    required this.open,
    required this.notify,
    this.refresh = _noRefresh,
    this.isCancelled = _never,
    this.timeout = const Duration(seconds: 15),
    this.pollEvery = const Duration(milliseconds: 500),
    this.refreshEvery = const Duration(seconds: 3),
    this.flaggedGrace = const Duration(seconds: 3),
  });

  static Future<void> _noRefresh() async {}
  static bool _never() => false;

  final String botProfileId;
  final String apiBase;
  final RoomRepository rooms;
  final RoomSubscriptionRepository subscriptions;
  final PendingJobRepository jobs;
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

  /// How long after a successful start a room the person left or deleted
  /// waits for a newer room before it is taken back.
  final Duration flaggedGrace;

  /// Opens the Overdo room, starting the conversation first when the person
  /// has none yet. Stops quietly once [isCancelled] says the screen is gone.
  Future<void> openOverdo() async {
    // Completing a room we missed the announcement of has its own bound, so
    // it cannot eat the time the room needs to arrive after a start.
    final existing = await _findAfterRefresh(DateTime.now().add(timeout));
    if (isCancelled()) return;
    if (existing != null) {
      await open(existing.id, existing.name);
      return;
    }

    notify('Starting Overdo…');
    final failure = await _start();
    if (isCancelled()) return;
    if (failure != null) {
      notify(failure);
      return;
    }

    // The room reaches the device through sync; keep completing what sync
    // delivered in part while waiting for it. The waiting time starts now,
    // and at least one lookup always follows a successful start.
    final waitStart = DateTime.now();
    final deadline = waitStart.add(timeout);
    var nextRefresh = waitStart;
    while (true) {
      if (!DateTime.now().isBefore(nextRefresh)) {
        await _refreshBefore(deadline);
        nextRefresh = DateTime.now().add(refreshEvery);
      }
      final over = !DateTime.now().isBefore(deadline);
      // The person chose to return: a room they left or deleted is accepted
      // once a new one has had a moment to arrive (the server hands back the
      // same room when it did not remove them).
      final allowFlagged =
          over || DateTime.now().difference(waitStart) >= flaggedGrace;
      final room = await _findRoom(allowFlagged: allowFlagged);
      if (isCancelled()) return;
      if (room != null) {
        if (room.flagged) {
          // The person is returning: a leave or delete still queued must not
          // run now (one already being sent finishes on the server; if it
          // took effect, the next tap starts a fresh room).
          await jobs.deleteRoomExitJobs(room.id);
          await rooms.clearLeftAndDeleted(room.id);
        }
        await open(room.id, room.name);
        return;
      }
      if (over) break;
      await Future<void>.delayed(pollEvery);
      if (isCancelled()) return;
    }
    notify('Overdo is taking a moment — it will appear in your chats.');
  }

  /// A refresh never outlasts [deadline]; one that fails changes nothing.
  Future<void> _refreshBefore(DateTime deadline) async {
    final left = deadline.difference(DateTime.now());
    if (left <= Duration.zero) return;
    try {
      await refresh().timeout(left);
    } catch (e) {
      AppLogger.warning('Overdo refresh failed', data: {'error': e.toString()});
    }
  }

  Future<({String id, String name, bool flagged})?> _findAfterRefresh(
    DateTime deadline,
  ) async {
    final room = await _findRoom();
    if (room != null) return room;
    // A room we missed the announcement of is completed first.
    await _refreshBefore(deadline);
    return _findRoom();
  }

  /// What to tell the person when the start call did not succeed, or null
  /// when it did.
  Future<String?> _start() async {
    try {
      final response = await send(
        '$apiBase/api/v1/conversations/start',
        method: 'POST',
        headers: const {'Content-Type': 'application/json'},
        body: jsonEncode({'timezone': await timezone(), 'channel': 'chat'}),
        timeout: const Duration(seconds: 15),
      );
      return _statusMessage(response.status);
    } catch (e) {
      AppLogger.warning('Overdo start failed', data: {'error': e.toString()});
      return _errorMessage(e);
    }
  }

  static const _signIn = 'Please sign out and back in to use Overdo.';
  static const _trouble =
      'Overdo is having trouble right now. Try again in a minute.';
  static const _offline =
      "Couldn't reach Overdo. Check your connection and try again.";

  String? _statusMessage(int status) {
    if (status >= 200 && status < 300) return null;
    if (status == 401 || status == 403) {
      // Tokens issued before Overdo existed lack its audience, and a refresh
      // cannot add one: only a fresh sign-in does.
      return _signIn;
    }
    if (status == 404) {
      return "Overdo isn't available yet. Please check back soon.";
    }
    return _trouble;
  }

  /// A call that threw: only a real network failure blames the connection;
  /// a session the runtime could not keep alive asks for a new sign-in.
  String _errorMessage(Object error) {
    if (error is AuthError) {
      switch (error.code) {
        case AuthErrorCode.networkTimeout:
        case AuthErrorCode.networkError:
        case AuthErrorCode.offline:
        case AuthErrorCode.discoveryFailed:
          return _offline;
        case AuthErrorCode.tokenRefreshFailed:
        case AuthErrorCode.tokenExpired:
        case AuthErrorCode.tokenExchangeFailed:
        case AuthErrorCode.refreshReuseDetected:
        case AuthErrorCode.loggedOutElsewhere:
        case AuthErrorCode.securityWipe:
        case AuthErrorCode.apiUnauthorized:
        case AuthErrorCode.apiForbidden:
        case AuthErrorCode.dpopNonceRequired:
        case AuthErrorCode.dpopInvalidProof:
          return _signIn;
        default:
          return _trouble;
      }
    }
    if (error is TimeoutException || error is SocketException) return _offline;
    return _trouble;
  }

  /// The person's Overdo room: an unmarked one is preferred; with
  /// [allowFlagged], one they left or deleted is the fallback.
  Future<({String id, String name, bool flagged})?> _findRoom({
    bool allowFlagged = false,
  }) async {
    ({String id, String name, bool flagged})? flaggedRoom;
    for (final room in await rooms.getAllRooms()) {
      if (room.type != 'bot') continue;
      final members = await subscriptions.getMembersForRoom(room.id);
      if (!members.any((m) => m.profileId == botProfileId)) continue;
      final flagged =
          room.metadata?['left'] == true || room.metadata?['deleted'] == true;
      if (!flagged) return (id: room.id, name: room.name, flagged: false);
      flaggedRoom ??= (id: room.id, name: room.name, flagged: true);
    }
    return allowFlagged ? flaggedRoom : null;
  }
}

/// Whether this build offers Overdo (its service profile is configured).
bool get overdoEnabled => ApiConfig.overdoBotProfile.isNotEmpty;

/// The app's [RoomRefresher]; it lives with the sync engine.
final roomRefresherProvider = FutureProvider<RoomRefresher?>(
  (ref) async => (await ref.watch(syncEngineProvider.future)).roomRefresher,
);

/// Runs the whole Overdo flow: open the room, starting the conversation when
/// there is none. A provider so a test can stand in for the network.
typedef OverdoFlow = Future<void> Function({
  required Future<void> Function(String roomId, String name) open,
  required void Function(String message) notify,
  required bool Function() isCancelled,
});

final overdoFlowProvider = Provider<OverdoFlow>(
  (ref) => ({required open, required notify, required isCancelled}) async {
    final runtime = ref.read(authRuntimeProvider);
    final refresher = await ref.read(roomRefresherProvider.future);
    await OverdoEntry(
      botProfileId: ApiConfig.overdoBotProfile,
      apiBase: ApiConfig.overdoApiUrl,
      rooms: ref.read(roomRepositoryProvider),
      subscriptions: ref.read(roomSubscriptionRepositoryProvider),
      jobs: ref.read(pendingJobRepositoryProvider),
      send: runtime.send,
      timezone: () async =>
          (await FlutterTimezone.getLocalTimezone()).identifier,
      open: open,
      notify: notify,
      refresh: refresher == null
          ? () async {}
          : () =>
                refresher.refreshBotRooms(ownedBy: ApiConfig.overdoBotProfile),
      isCancelled: isCancelled,
    ).openOverdo();
  },
);
