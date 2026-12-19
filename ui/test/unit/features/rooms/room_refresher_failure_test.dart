import 'dart:async';

import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/db/database.dart';
import 'package:stawi/features/rooms/data/room_refresher.dart';
import 'package:stawi/features/rooms/data/room_repository.dart';
import 'package:stawi/features/rooms/data/room_subscription_repository.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../test_helpers/test_database.dart';

/// A server that can be told to fail, counting what it is asked.
class _Server {
  final Map<String, pb.Room> rooms = {};
  bool getRoomFails = false;
  bool membersFail = false;
  bool notFoundThrown = false;
  Future<void> Function()? duringMembers;
  final Map<String, int> getRoomCalls = {};
  int memberCalls = 0;
  int running = 0;
  int maxRunning = 0;

  int get totalGetRoom => getRoomCalls.values.fold(0, (a, b) => a + b);

  Future<pb.GetRoomResponse> getRoom(pb.GetRoomRequest request) async {
    getRoomCalls.update(request.roomId, (n) => n + 1, ifAbsent: () => 1);
    running++;
    if (running > maxRunning) maxRunning = running;
    await Future<void>.delayed(const Duration(milliseconds: 1));
    running--;
    if (notFoundThrown) {
      throw connect.ConnectException(connect.Code.notFound, 'no such room');
    }
    if (getRoomFails) {
      throw connect.ConnectException(connect.Code.unavailable, 'down');
    }
    final room = rooms[request.roomId];
    return room == null
        ? pb.GetRoomResponse(error: pb.ErrorDetail(code: 5))
        : pb.GetRoomResponse(room: room);
  }

  Future<pb.SearchRoomSubscriptionsResponse> members(
    pb.SearchRoomSubscriptionsRequest request,
  ) async {
    memberCalls++;
    await duringMembers?.call();
    if (membersFail) {
      throw connect.ConnectException(connect.Code.unavailable, 'down');
    }
    return pb.SearchRoomSubscriptionsResponse(
      roomId: request.roomId,
      members: [
        pb.RoomSubscription(
          id: 'sub-${request.roomId}',
          roomId: request.roomId,
          member: pb.ContactLink(profileId: 'someone'),
          roles: ['member'],
        ),
      ],
    );
  }
}

void main() {
  late AppDatabase db;
  late RoomRepository rooms;
  late RoomSubscriptionRepository subs;
  late _Server server;
  late RoomRefresher refresher;

  RoomRefresher build({
    Duration sweepInterval = Duration.zero,
    int showAfterFailures = 3,
  }) => RoomRefresher(
    rooms: rooms,
    subscriptions: subs,
    getRoom: server.getRoom,
    fetchRooms: (_) => const Stream.empty(),
    fetchMembers: server.members,
    minInterval: Duration.zero,
    retryDelays: List.filled(3, const Duration(milliseconds: 5)),
    showAfterFailures: showAfterFailures,
    sweepInterval: sweepInterval,
  );

  setUp(() {
    db = createTestDatabase();
    rooms = RoomRepository(db);
    subs = RoomSubscriptionRepository(db);
    server = _Server();
    refresher = build();
  });
  tearDown(() {
    refresher.dispose();
    return db.close();
  });

  /// A room known only as a stub that holds one message.
  Future<void> stub(String id, {String? metadata}) async {
    await db.customStatement(
      'INSERT INTO rooms (id, last_event_id, metadata) VALUES (?, ?, ?)',
      [id, 'e-$id', metadata],
    );
  }

  void serverHas(String id, {pb.RoomType? type}) {
    server.rooms[id] = pb.Room(
      id: id,
      name: 'Room $id',
      type: type ?? pb.RoomType.ROOM_TYPE_GROUP,
    );
  }

  Future<List<String>> listed() async => [
    for (final r in await rooms.getRoomsWithLastMessage()) r.id,
  ];

  test('a first failed fetch with no further event is retried', () async {
    await stub('r1');
    serverHas('r1');
    server.getRoomFails = true;

    final first = refresher.refreshRoom('r1');
    await first;
    expect(await listed(), isEmpty);

    server.getRoomFails = false;
    await refresher.whenIdle(includeRetries: true);

    expect(await listed(), ['r1']);
    expect((await rooms.getRoomById('r1'))!.type, 'group');
    expect(server.getRoomCalls['r1'], 2);
  });

  test('when the members call fails an ordinary room is still stored, and '
      'its members are retried', () async {
    await stub('r1');
    serverHas('r1');
    server.membersFail = true;

    await refresher.refreshRoom('r1');
    expect(await listed(), ['r1']);
    expect((await rooms.getRoomById('r1'))!.name, 'Room r1');
    expect(await subs.getMembersForRoom('r1'), isEmpty);

    server.membersFail = false;
    await refresher.whenIdle(includeRetries: true);

    expect(await subs.getMembersForRoom('r1'), hasLength(1));
    expect(server.getRoomCalls['r1'], 1, reason: 'only the members are asked');
  });

  test('a bot room still waits for its members', () async {
    await stub('bot-1');
    serverHas('bot-1', type: pb.RoomType.ROOM_TYPE_BOT);
    server.membersFail = true;

    await refresher.refreshRoom('bot-1');

    expect((await rooms.getRoomById('bot-1'))!.type, isEmpty);
    expect(await listed(), isEmpty);

    server.membersFail = false;
    await refresher.whenIdle(includeRetries: true);
    expect(await listed(), ['bot-1']);
  });

  test('a room holding messages is listed when its fetch keeps failing, '
      'and completed when the server returns', () async {
    await stub('r1');
    serverHas('r1');
    server.getRoomFails = true;

    await refresher.refreshRoom('r1');
    await refresher.whenIdle(includeRetries: true);

    expect(await listed(), ['r1'], reason: 'shown as before stubs were hidden');
    expect(server.getRoomCalls['r1'], 4, reason: 'one try and three retries');

    server.getRoomFails = false;
    await refresher.refreshTypeless();
    await refresher.whenIdle();
    expect((await rooms.getRoomById('r1'))!.type, 'group');
    expect(await listed(), ['r1']);
  });

  test('a stub without messages stays hidden while its fetch fails', () async {
    await db.customStatement("INSERT INTO rooms (id) VALUES ('empty')");
    server.getRoomFails = true;

    await refresher.refreshRoom('empty');
    await refresher.whenIdle(includeRetries: true);

    expect(await listed(), isEmpty);
  });

  test('offline at startup, then a reconnect completes the room', () async {
    await stub('r1');
    serverHas('r1');
    server.getRoomFails = true;

    await refresher.refreshTypeless();
    expect(await listed(), isEmpty);
    expect(server.getRoomCalls['r1'], 1);

    server.getRoomFails = false;
    await refresher.refreshTypeless();

    expect(await listed(), ['r1']);
    expect((await rooms.getRoomById('r1'))!.type, 'group');
  });

  test('a left or deleted room never returns', () async {
    await stub('left', metadata: '{"left":true}');
    await stub('gone', metadata: '{"deleted":true}');
    serverHas('left');
    serverHas('gone');
    server.getRoomFails = true;

    await refresher.refreshTypeless();
    await refresher.refreshRoom('left');
    await refresher.refreshRoom('gone');
    await refresher.whenIdle(includeRetries: true);
    expect(await listed(), isEmpty);

    server.getRoomFails = false;
    await refresher.refreshTypeless();
    await refresher.refreshRoom('left');
    await refresher.whenIdle(includeRetries: true);

    expect(server.totalGetRoom, 0, reason: 'never even asked about them');
    expect(await listed(), isEmpty);
    expect((await rooms.getRoomById('left'))!.type, isEmpty);
  });

  test('200 typeless rooms make a bounded number of requests', () async {
    for (var i = 0; i < 200; i++) {
      await stub('r$i');
      serverHas('r$i');
    }

    await Future.wait([
      refresher.refreshTypeless(),
      refresher.refreshTypeless(),
      refresher.refreshTypeless(),
    ]);
    await refresher.refreshTypeless();

    expect(server.totalGetRoom, 200, reason: 'once per room, by id');
    expect(server.maxRunning, lessThanOrEqualTo(4));
    expect((await listed()).length, 200);
  });

  test('200 rooms failing do not schedule retries of their own', () async {
    for (var i = 0; i < 200; i++) {
      await stub('r$i');
    }
    server.getRoomFails = true;
    final slow = build(sweepInterval: const Duration(minutes: 1));

    await slow.refreshTypeless();
    await slow.refreshTypeless();
    await slow.whenIdle(includeRetries: true);

    expect(server.totalGetRoom, 200, reason: 'one sweep, no timers');
    slow.dispose();
  });

  test('sign-out cancels waiting retries', () async {
    await stub('r1');
    server.getRoomFails = true;
    await refresher.refreshRoom('r1');

    refresher.dispose();
    await Future<void>.delayed(const Duration(milliseconds: 40));

    expect(server.getRoomCalls['r1'], 1);
  });

  test('a room the server does not know is not retried', () async {
    await stub('ghost');

    await refresher.refreshRoom('ghost');
    await refresher.whenIdle(includeRetries: true);

    expect(server.getRoomCalls['ghost'], 1);
  });

  test('while a retry is waiting for a room it is not fetched again', () async {
    await stub('r1');
    server.getRoomFails = true;
    final slow = RoomRefresher(
      rooms: rooms,
      subscriptions: subs,
      getRoom: server.getRoom,
      fetchRooms: (_) => const Stream.empty(),
      fetchMembers: server.members,
      minInterval: Duration.zero,
      retryDelays: const [Duration(minutes: 5)],
    );

    await slow.refreshRoom('r1');
    await slow.refreshRoom('r1');
    await slow.refreshRoom('r1');

    expect(server.getRoomCalls['r1'], 1);
    slow.dispose();
  });

  test('a thrown not found is final, not retried', () async {
    await stub('ghost');
    server.notFoundThrown = true;

    await refresher.refreshRoom('ghost');
    await refresher.whenIdle(includeRetries: true);

    expect(server.getRoomCalls['ghost'], 1);
    expect(await listed(), isEmpty);
  });

  test('a room left while its fetch was under way is not completed', () async {
    await stub('r1');
    serverHas('r1');
    server.duringMembers = () async {
      await db.customStatement(
        "UPDATE rooms SET metadata = '{\"left\":true}' WHERE id = 'r1'",
      );
    };

    await refresher.refreshRoom('r1');
    await refresher.whenIdle(includeRetries: true);

    expect((await rooms.getRoomById('r1'))!.type, isEmpty);
    expect(await listed(), isEmpty);
  });

  test('bot room scan reads every page, up to a bound', () async {
    final requested = <String?>[];
    final pages = {
      '': pb.SearchRoomsResponse(
        data: [pb.Room(id: 'g1', type: pb.RoomType.ROOM_TYPE_GROUP)],
        nextCursor: 'p2',
      ),
      'p2': pb.SearchRoomsResponse(
        data: [
          pb.Room(
            id: 'bot-late',
            name: 'Overdo',
            type: pb.RoomType.ROOM_TYPE_BOT,
          ),
        ],
      ),
    };
    final scanning = RoomRefresher(
      rooms: rooms,
      subscriptions: subs,
      getRoom: server.getRoom,
      fetchRooms: (request) {
        requested.add(request.cursor.page);
        return Stream.value(pages[request.cursor.page]!);
      },
      fetchMembers: server.members,
    );

    await scanning.refreshBotRooms();

    expect(requested, ['', 'p2']);
    expect((await rooms.getRoomById('bot-late'))!.type, 'bot');
    scanning.dispose();
  });

  test('bot room scan stops when the server never ends the pages', () async {
    var calls = 0;
    final scanning = RoomRefresher(
      rooms: rooms,
      subscriptions: subs,
      getRoom: server.getRoom,
      fetchRooms: (request) {
        calls++;
        return Stream.value(
          pb.SearchRoomsResponse(
            data: [pb.Room(id: 'g$calls', type: pb.RoomType.ROOM_TYPE_GROUP)],
            nextCursor: 'p$calls',
          ),
        );
      },
      fetchMembers: server.members,
    );

    await scanning.refreshBotRooms();

    expect(calls, 20);
    scanning.dispose();
  });
}
