import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/db/database.dart' hide Room;
import 'package:stawi/core/sync/pending_job.dart';
import 'package:stawi/core/sync/pending_job_repository.dart';
import 'package:stawi/features/overdo/overdo_entry.dart';
import 'package:stawi/features/rooms/data/room_repository.dart';
import 'package:stawi/features/rooms/data/room_subscription_repository.dart';
import 'package:stawi/features/rooms/domain/room.dart';

import '../../../test_helpers/test_database.dart';

const _overdo = 'overdo-profile';

class _Recorder {
  final calls = <({String path, String method, Object? body})>[];
  int status = 200;

  Future<ApiResponse> call(
    String path, {
    String method = 'GET',
    Map<String, String>? headers,
    Object? body,
    Duration? timeout,
  }) async {
    calls.add((path: path, method: method, body: body));
    return ApiResponse(status: status, headers: const {}, body: Uint8List(0));
  }
}

void main() {
  late AppDatabase db;
  late RoomRepository rooms;
  late RoomSubscriptionRepository subs;
  late PendingJobRepository jobs;
  late _Recorder api;
  late List<String> opened;
  late List<String> notices;
  var cancelled = false;
  var refreshes = 0;

  setUp(() {
    db = createTestDatabase();
    rooms = RoomRepository(db);
    subs = RoomSubscriptionRepository(db);
    jobs = PendingJobRepository(db);
    api = _Recorder();
    opened = [];
    notices = [];
    cancelled = false;
    refreshes = 0;
  });
  tearDown(() => db.close());

  Future<void> botRoom(String id, String name, String ownerProfile) async {
    await rooms.insertRoom(Room(id: id, name: name, type: 'bot'));
    await subs.createSubscription(
      id: 'sub-$id',
      roomId: id,
      profileId: ownerProfile,
      role: 'owner',
    );
  }

  OverdoEntry entry({Duration timeout = const Duration(seconds: 2)}) =>
      OverdoEntry(
        botProfileId: _overdo,
        apiBase: 'https://api.test/overdo',
        rooms: rooms,
        subscriptions: subs,
        jobs: jobs,
        send: api.call,
        timezone: () async => 'Africa/Nairobi',
        open: (id, name) async => opened.add(id),
        notify: notices.add,
        refresh: () async => refreshes++,
        isCancelled: () => cancelled,
        refreshEvery: const Duration(milliseconds: 30),
        timeout: timeout,
        pollEvery: const Duration(milliseconds: 10),
      );

  test('opens existing Overdo room without calling start', () async {
    await botRoom('r1', 'Anything', _overdo);

    await entry().openOverdo();

    expect(opened, ['r1']);
    expect(api.calls, isEmpty);
  });

  test("ignores another service's bot room named Overdo", () async {
    await botRoom('other', 'Overdo', 'someone-else');

    final e = entry(timeout: const Duration(milliseconds: 80));
    await e.openOverdo();

    expect(opened, isEmpty);
    expect(api.calls, hasLength(1));
  });

  test('starts and opens when room arrives', () async {
    final e = entry();
    final done = e.openOverdo();
    await Future<void>.delayed(const Duration(milliseconds: 50));
    await botRoom('new-room', 'Overdo', _overdo);
    await done;

    expect(notices.first, 'Starting Overdo…');
    expect(opened, ['new-room']);
  });

  test('posts device timezone', () async {
    final e = entry(timeout: const Duration(milliseconds: 50));
    await e.openOverdo();

    final call = api.calls.single;
    expect(call.path, 'https://api.test/overdo/api/v1/conversations/start');
    expect(call.method, 'POST');
    expect(jsonDecode(call.body! as String), {
      'timezone': 'Africa/Nairobi',
      'channel': 'chat',
    });
  });

  test('says it will appear when the room is slow', () async {
    final e = entry(timeout: const Duration(milliseconds: 50));
    await e.openOverdo();

    expect(opened, isEmpty);
    expect(
      notices.last,
      'Overdo is taking a moment — it will appear in your chats.',
    );
  });

  test(
    '5xx and 429 say Overdo is having trouble, not the connection',
    () async {
      for (final status in [500, 503, 429]) {
        notices.clear();
        api.status = status;
        await entry().openOverdo();

        expect(opened, isEmpty);
        expect(
          notices.last,
          'Overdo is having trouble right now. Try again in a minute.',
          reason: '$status',
        );
      }
    },
  );

  test('401 and 403 ask the person to sign in again', () async {
    for (final status in [401, 403]) {
      notices.clear();
      api.status = status;
      await entry().openOverdo();

      expect(opened, isEmpty);
      expect(notices.last, 'Please sign out and back in to use Overdo.');
    }
  });

  test('a 404 (feature off) is a friendly message', () async {
    api.status = 404;
    await entry().openOverdo();

    expect(opened, isEmpty);
    expect(notices.last, contains("isn't available yet"));
  });

  test('a network error is a friendly message', () async {
    final e = OverdoEntry(
      botProfileId: _overdo,
      apiBase: 'https://api.test/overdo',
      rooms: rooms,
      subscriptions: subs,
      jobs: jobs,
      send: (path, {method = 'GET', headers, body, timeout}) =>
          throw const SocketException('offline'),
      timezone: () async => 'UTC',
      open: (id, name) async => opened.add(id),
      notify: notices.add,
    );
    await e.openOverdo();

    expect(opened, isEmpty);
    expect(notices.last, contains('Check your connection'));
  });

  test('refreshes partly-synced rooms while it waits', () async {
    final e = entry(timeout: const Duration(milliseconds: 150));
    await e.openOverdo();

    expect(refreshes, greaterThan(1));
  });

  test('stops polling and stays quiet once the screen is gone', () async {
    final e = entry(timeout: const Duration(seconds: 5));
    final done = e.openOverdo();
    await Future<void>.delayed(const Duration(milliseconds: 60));
    cancelled = true;
    final before = notices.length;
    await done.timeout(const Duration(seconds: 1));

    expect(notices.length, before);
    expect(opened, isEmpty);
  });

  OverdoEntry entryWith({
    required OverdoSend send,
    Future<void> Function()? refresh,
    Duration timeout = const Duration(milliseconds: 200),
    Duration flaggedGrace = const Duration(seconds: 3),
  }) => OverdoEntry(
    botProfileId: _overdo,
    apiBase: 'https://api.test/overdo',
    rooms: rooms,
    subscriptions: subs,
    jobs: jobs,
    send: send,
    timezone: () async => 'UTC',
    open: (id, name) async => opened.add(id),
    notify: notices.add,
    refresh: refresh ?? () async {},
    timeout: timeout,
    flaggedGrace: flaggedGrace,
    pollEvery: const Duration(milliseconds: 10),
  );

  group('a call that throws', () {
    Future<String> messageFor(Object error) async {
      notices.clear();
      await entryWith(
        // ignore: only_throw_errors
        send: (path, {method = 'GET', headers, body, timeout}) => throw error,
      ).openOverdo();
      return notices.last;
    }

    test('an expired or refused session asks for a new sign-in', () async {
      for (final code in [
        AuthErrorCode.tokenRefreshFailed,
        AuthErrorCode.tokenExpired,
        AuthErrorCode.loggedOutElsewhere,
        AuthErrorCode.apiUnauthorized,
        AuthErrorCode.apiForbidden,
      ]) {
        expect(
          await messageFor(AuthError(code, 'no')),
          'Please sign out and back in to use Overdo.',
          reason: code.name,
        );
      }
    });

    test('only real network failures blame the connection', () async {
      for (final error in [
        AuthError(AuthErrorCode.networkError, 'down'),
        AuthError(AuthErrorCode.offline, 'down'),
        TimeoutException('slow'),
        const SocketException('no route'),
      ]) {
        expect(await messageFor(error), contains('Check your connection'));
      }
    });

    test('anything else says Overdo is having trouble', () async {
      for (final error in [
        StateError('bug'),
        AuthError(AuthErrorCode.apiServerError, 'boom'),
      ]) {
        expect(await messageFor(error), contains('having trouble'));
      }
    });
  });

  test('a refresh that never finishes does not outlast the deadline', () async {
    final stuck = Completer<void>();
    final watch = Stopwatch()..start();
    await entryWith(
      send: api.call,
      refresh: () => stuck.future,
      timeout: const Duration(milliseconds: 150),
    ).openOverdo();

    expect(watch.elapsed, lessThan(const Duration(seconds: 2)));
    expect(notices.last, contains('taking a moment'));
  });

  Future<void> leftRoom(String id) async {
    await rooms.insertRoom(
      Room(
        id: id,
        name: 'Overdo',
        type: 'bot',
        metadata: {'left': true, 'deleted': true, 'pendingSync': true},
      ),
    );
    await subs.createSubscription(
      id: 'sub-$id',
      roomId: id,
      profileId: _overdo,
      role: 'owner',
    );
  }

  test('only a left room exists: start, then it is taken back', () async {
    await leftRoom('old');

    await entryWith(
      send: api.call,
      timeout: const Duration(seconds: 2),
      flaggedGrace: const Duration(milliseconds: 60),
    ).openOverdo();

    expect(api.calls, hasLength(1));
    expect(opened, ['old']);
    final room = (await rooms.getRoomById('old'))!;
    expect(room.metadata?['left'], isNull);
    expect(room.metadata?['deleted'], isNull);
  });

  test(
    'taking a left room back drops its leave jobs, not other rooms',
    () async {
      await leftRoom('old');
      await jobs.addJob(JobType.leaveRoom, {'id': 'old'});
      await jobs.addJob(JobType.deleteRoom, {'id': 'old'});
      final failing = await jobs.addJob(JobType.leaveRoom, {'id': 'old'});
      await jobs.markJobFailed(failing, errorMessage: 'denied');
      await jobs.addJob(JobType.leaveRoom, {'id': 'someone-elses'});
      await jobs.addJob(JobType.updateRoom, {'id': 'old'});

      await entryWith(
        send: api.call,
        timeout: const Duration(seconds: 2),
        flaggedGrace: const Duration(milliseconds: 60),
      ).openOverdo();

      expect(opened, ['old']);
      expect(
        await jobs.getFailedJobs(),
        isEmpty,
        reason: 'no failed-job banner',
      );
      final remaining = {
        for (final j in await jobs.getPendingJobs()) (j.type, j.payload['id']),
      };
      expect(remaining, {
        (JobType.leaveRoom, 'someone-elses'),
        (JobType.updateRoom, 'old'),
      });
    },
  );

  test('a new room beats a left one', () async {
    await leftRoom('old');

    final done = entryWith(
      send: api.call,
      timeout: const Duration(seconds: 2),
      flaggedGrace: const Duration(milliseconds: 300),
    ).openOverdo();
    await Future<void>.delayed(const Duration(milliseconds: 50));
    await botRoom('fresh', 'Overdo', _overdo);
    await done;

    expect(opened, ['fresh']);
    expect((await rooms.getRoomById('old'))!.metadata?['left'], isTrue);
  });

  test('a slow start still gets the full waiting time', () async {
    final e = entryWith(
      send: (path, {method = 'GET', headers, body, timeout}) async {
        // Longer than the whole waiting time.
        await Future<void>.delayed(const Duration(milliseconds: 300));
        await botRoom('late', 'Overdo', _overdo);
        return ApiResponse(status: 200, headers: const {}, body: Uint8List(0));
      },
    );
    await e.openOverdo();

    expect(opened, ['late']);
  });
}
