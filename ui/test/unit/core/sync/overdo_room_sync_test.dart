import 'dart:async';
import 'dart:typed_data';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:drift/drift.dart' show Value;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/crypto/e2e_encryption_service.dart';
import 'package:stawi/core/db/database.dart' hide Room;
import 'package:stawi/core/networking/api_config.dart';
import 'package:stawi/core/settings/settings_service.dart';
import 'package:stawi/core/sync/pending_job_repository.dart';
import 'package:stawi/core/sync/sync_engine.dart';
import 'package:stawi/features/messages/data/message_repository.dart';
import 'package:stawi/features/messages/data/read_receipt_repository.dart';
import 'package:stawi/features/overdo/overdo_entry.dart';
import 'package:stawi/features/rooms/data/room_refresher.dart';
import 'package:stawi/features/rooms/data/room_repository.dart';
import 'package:stawi/features/rooms/data/room_service.dart';
import 'package:stawi/features/rooms/data/room_subscription_repository.dart';
import 'package:stawi/features/rooms/data/room_subscription_service.dart';
import 'package:stawi/features/rooms/data/room_sync_manager.dart';
import 'package:stawi/features/rooms/domain/room.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../test_helpers/test_database.dart';

const _overdo = 'overdo-profile';
const _room = 'overdo-room';

class _Runtime extends Fake implements AuthRuntime {
  @override
  Future<UserClaims> getUserClaims() async =>
      const UserClaims({'sub': 'me', 'contact_id': 'my-contact'});
}

/// A transport that serves the chat API from what the server would hold for
/// the person's Overdo room.
class _ServerTransport implements connect.Transport {
  int roomFetches = 0;
  int memberFetches = 0;

  /// Rooms the server has, by id.
  final Map<String, pb.Room> serverRooms = {
    _room: pb.Room(id: _room, name: 'Overdo', type: pb.RoomType.ROOM_TYPE_BOT),
  };

  /// Rooms whose member list the server fails to give.
  final Set<String> failMembersFor = {};

  /// When set, member lists wait for it.
  Completer<void>? memberGate;

  /// When set, room fetches wait for it.
  Completer<void>? roomGate;

  @override
  Future<connect.UnaryResponse<I, O>> unary<I extends Object, O extends Object>(
    connect.Spec<I, O> spec,
    I input, [
    connect.CallOptions? options,
  ]) async {
    final Object out;
    if (input is pb.GetRoomRequest) {
      roomFetches++;
      await roomGate?.future;
      final room = serverRooms[input.roomId];
      out = room == null
          ? pb.GetRoomResponse(error: pb.ErrorDetail(code: 5))
          : pb.GetRoomResponse(room: room);
    } else if (input is pb.SearchRoomSubscriptionsRequest) {
      memberFetches++;
      await memberGate?.future;
      if (failMembersFor.contains(input.roomId)) {
        throw connect.ConnectException(connect.Code.internal, 'boom');
      }
      out = pb.SearchRoomSubscriptionsResponse(
        roomId: input.roomId,
        members: [
          pb.RoomSubscription(
            id: 'sub-bot-${input.roomId}',
            roomId: input.roomId,
            member: pb.ContactLink(profileId: _overdo),
            roles: ['owner'],
          ),
          pb.RoomSubscription(
            id: 'sub-me-${input.roomId}',
            roomId: input.roomId,
            member: pb.ContactLink(profileId: 'me', contactId: 'my-contact'),
            roles: ['member'],
          ),
        ],
      );
    } else {
      throw UnimplementedError(spec.procedure);
    }
    return connect.UnaryResponse(
      spec,
      connect.Headers(),
      out as O,
      connect.Headers(),
    );
  }

  @override
  Future<connect.StreamResponse<I, O>>
  stream<I extends Object, O extends Object>(
    connect.Spec<I, O> spec,
    Stream<I> input, [
    connect.CallOptions? options,
  ]) async {
    final out = pb.SearchRoomsResponse(data: serverRooms.values);
    return connect.StreamResponse(
      spec,
      connect.Headers(),
      Stream<O>.value(out as O),
      connect.Headers(),
    );
  }
}

class _Jobs extends Fake implements PendingJobRepository {}

class _Crypto extends Fake implements E2EEncryptionService {}

class _Receipts extends Fake implements ReadReceiptRepository {}

class _Settings extends Fake implements SettingsService {}

pb.StreamResponse _event(pb.RoomEvent e) => pb.StreamResponse(message: e);

/// What the server sends when it creates the person's Overdo room: a
/// member-added announcement, then the coach's first message.
List<pb.StreamResponse> _serverCreatesRoom() => [
  _event(
    pb.RoomEvent(
      id: 'e1',
      roomId: _room,
      type: pb.RoomEventType.ROOM_EVENT_TYPE_SYSTEM,
      payload: pb.Payload(
        roomChange: pb.RoomChangeContent(
          action: pb.RoomChangeAction.ROOM_CHANGE_ACTION_MEMBER_ADDED,
          targetSubscriptionIds: ['sub-bot-$_room', 'sub-me-$_room'],
        ),
      ),
    ),
  ),
  _event(
    pb.RoomEvent(
      id: 'e2',
      roomId: _room,
      subscriptionId: 'sub-bot-$_room',
      type: pb.RoomEventType.ROOM_EVENT_TYPE_MESSAGE,
      payload: pb.Payload(text: pb.TextContent(body: 'Hi, I am Overdo')),
    ),
  ),
];

void main() {
  late AppDatabase db;
  late RoomRepository rooms;
  late RoomSubscriptionRepository subs;
  late SyncEngine engine;
  late RoomRefresher refresher;
  late _ServerTransport server;
  late List<String> opened;

  setUp(() {
    db = createTestDatabase();
    rooms = RoomRepository(db);
    subs = RoomSubscriptionRepository(db);
    server = _ServerTransport();
    opened = [];
    final runtime = _Runtime();
    final chat = pb.ChatServiceClient(server);
    refresher = RoomRefresher(
      rooms: rooms,
      subscriptions: subs,
      getRoom: chat.getRoom,
      fetchRooms: chat.searchRooms,
      fetchMembers: chat.searchRoomSubscriptions,
    );
    engine = SyncEngine(
      pb.GatewayServiceClient(server),
      pb.ChatServiceClient(server),
      MessageRepository(db),
      _Jobs(),
      runtime,
      subs,
      RoomSubscriptionService(subs),
      _Crypto(),
      _Receipts(),
      RoomSyncManager(runtime, subs),
      rooms,
      settingsService: _Settings(),
      database: db,
      roomRefresher: refresher,
    );
  });
  tearDown(() {
    refresher.dispose();
    return db.close();
  });

  OverdoEntry entry() => OverdoEntry(
    botProfileId: _overdo,
    apiBase: 'https://api.test/overdo',
    rooms: rooms,
    subscriptions: subs,
    jobs: PendingJobRepository(db),
    send: (path, {method = 'GET', headers, body, timeout}) async =>
        ApiResponse(status: 200, headers: const {}, body: Uint8List(0)),
    timezone: () async => 'UTC',
    open: (id, name) async => opened.add(id),
    notify: (_) {},
    timeout: const Duration(milliseconds: 300),
    pollEvery: const Duration(milliseconds: 20),
  );

  test('a room the server creates while the app runs is found', () async {
    for (final response in _serverCreatesRoom()) {
      await engine.handleStreamResponse(response);
    }
    await refresher.whenIdle();
    await entry().openOverdo();

    expect(opened, [_room]);
  });

  test('after a restart an id-only room already stored is completed', () async {
    // What an earlier run left behind: a stub row and members by id only.
    await db.into(db.rooms).insert(RoomsCompanion.insert(id: _room));
    await subs.createSubscription(id: 'sub-bot-$_room', roomId: _room);
    await subs.createSubscription(id: 'sub-me-$_room', roomId: _room);

    final e = OverdoEntry(
      botProfileId: _overdo,
      apiBase: 'https://api.test/overdo',
      rooms: rooms,
      subscriptions: subs,
      jobs: PendingJobRepository(db),
      send: (path, {method = 'GET', headers, body, timeout}) async =>
          throw StateError('start must not be needed'),
      timezone: () async => 'UTC',
      open: (id, name) async => opened.add(id),
      notify: (_) {},
      refresh: refresher.refreshBotRooms,
    );
    await e.openOverdo();

    expect(opened, [_room]);
  });

  test(
    'a member sync fills a missing profile, never replaces stored data',
    () async {
      await db.into(db.rooms).insert(RoomsCompanion.insert(id: _room));
      await subs.createSubscription(id: 'sub-bot', roomId: _room);
      await subs.createSubscription(
        id: 'sub-bot',
        roomId: _room,
        profileId: _overdo,
        role: 'owner',
      );
      // Later, different or emptier answers change nothing that is stored.
      await subs.createSubscription(
        id: 'sub-bot',
        roomId: _room,
        profileId: 'someone-else',
        role: 'member',
      );
      await subs.createSubscription(
        id: 'sub-bot',
        roomId: _room,
        profileId: '',
      );

      final member = (await subs.getMembersForRoom(_room)).single;
      expect(member.profileId, _overdo);
      expect(member.role, 'owner');
    },
  );

  group('ordinary rooms', () {
    pb.StreamResponse change(
      pb.RoomChangeAction action, {
      String room = 'unknown-room',
      String actor = '',
    }) => _event(
      pb.RoomEvent(
        id: 'x-${action.value}-$room',
        roomId: room,
        subscriptionId: actor,
        type: pb.RoomEventType.ROOM_EVENT_TYPE_SYSTEM,
        payload: pb.Payload(
          roomChange: pb.RoomChangeContent(
            action: action,
            actorSubscriptionId: actor,
            targetSubscriptionIds: ['t1'],
          ),
        ),
      ),
    );

    pb.StreamResponse message(String id, String room) => _event(
      pb.RoomEvent(
        id: id,
        roomId: room,
        subscriptionId: 'someone',
        type: pb.RoomEventType.ROOM_EVENT_TYPE_MESSAGE,
        payload: pb.Payload(text: pb.TextContent(body: 'hi')),
      ),
    );

    test('deleted or removed events for an unknown room add nothing', () async {
      for (final action in [
        pb.RoomChangeAction.ROOM_CHANGE_ACTION_DELETED,
        pb.RoomChangeAction.ROOM_CHANGE_ACTION_MEMBER_REMOVED,
      ]) {
        await engine.handleStreamResponse(change(action, actor: 'actor-sub'));
      }
      await refresher.whenIdle();

      expect(await rooms.getRoomsWithLastMessage(), isEmpty);
      expect(server.roomFetches, 0);
    });

    test('an announced room is not listed until it is fetched whole', () async {
      server.roomGate = Completer();
      await engine.handleStreamResponse(_serverCreatesRoom().first);
      await Future<void>.delayed(const Duration(milliseconds: 30));
      expect(await rooms.getRoomsWithLastMessage(), isEmpty);

      server.roomGate!.complete();
      await refresher.whenIdle();

      final after = await rooms.getRoomsWithLastMessage();
      expect(after.single.name, 'Overdo');
    });

    test('contact-only members of a complete room cause no calls', () async {
      await rooms.insertRoom(
        const Room(id: 'group-1', name: 'Friends', type: 'group'),
      );
      await subs.createSubscription(
        id: 's1',
        roomId: 'group-1',
        contactId: 'c1',
      );
      await engine.handleStreamResponse(message('m1', 'group-1'));
      await engine.handleStreamResponse(
        change(
          pb.RoomChangeAction.ROOM_CHANGE_ACTION_MEMBER_ADDED,
          room: 'group-1',
        ),
      );
      await refresher.whenIdle();
      server.serverRooms.clear();
      await refresher.refreshBotRooms();

      expect(server.roomFetches, 0);
      expect(server.memberFetches, 0);
    });

    test('a burst of messages in one unknown room is one fetch', () async {
      for (var i = 0; i < 5; i++) {
        await engine.handleStreamResponse(message('b$i', 'ghost-room'));
      }
      await refresher.whenIdle();

      expect(server.roomFetches, 1);
    });

    test(
      'a left room is not brought back by an event, only by the entry',
      () async {
        await rooms.insertRoom(
          const Room(id: _room, name: '', type: '', metadata: {'left': true}),
        );
        await subs.createSubscription(
          id: 'sub-bot-$_room',
          roomId: _room,
          profileId: _overdo,
        );
        await refresher.refreshRoom(_room);

        expect(server.roomFetches, 0);
        expect((await rooms.getRoomById(_room))!.type, isEmpty);

        // The Overdo entry completes it: the person may be returning.
        await refresher.refreshBotRooms(ownedBy: _overdo);
        final room = (await rooms.getRoomById(_room))!;
        expect(room.type, 'bot');
        expect(room.name, 'Overdo');
        expect(room.metadata?['left'], isTrue, reason: "flags are the entry's");
      },
    );

    test('a left bot room owned by someone else is never completed', () async {
      await rooms.insertRoom(
        const Room(id: _room, name: '', type: '', metadata: {'left': true}),
      );
      await subs.createSubscription(
        id: 'sub-other',
        roomId: _room,
        profileId: 'another-service',
      );

      await refresher.refreshBotRooms(ownedBy: _overdo);

      expect((await rooms.getRoomById(_room))!.type, isEmpty);
      expect(server.memberFetches, 0);
    });
  });

  group('refreshing', () {
    test('one room failing does not stop the next', () async {
      server.serverRooms['second'] = pb.Room(
        id: 'second',
        name: 'Overdo 2',
        type: pb.RoomType.ROOM_TYPE_BOT,
      );
      server.failMembersFor.add(_room);

      await refresher.refreshBotRooms();

      expect(await rooms.getRoomById('second'), isNotNull);
      expect(await subs.getMembersForRoom('second'), hasLength(2));
    });

    test('a late answer does not bring back a removed member', () async {
      server.memberGate = Completer();
      final refreshing = refresher.refreshRoom(_room);
      await Future<void>.delayed(const Duration(milliseconds: 20));
      refresher.noteRemoved(['sub-bot-$_room']);
      server.memberGate!.complete();
      await refreshing;

      final ids = (await subs.getMembersForRoom(_room)).map((m) => m.id);
      expect(ids, ['sub-me-$_room']);
    });
  });

  group('group changes', () {
    const photo =
        '${ApiConfig.filesBaseUrl}/v1/public/media/files.test/photo_1';

    pb.Room group(String name, Map<String, String> metadata) => pb.Room(
      id: 'g',
      name: name,
      type: pb.RoomType.ROOM_TYPE_GROUP,
      metadata: pb.Struct(
        fields: [
          for (final e in metadata.entries)
            MapEntry(e.key, pb.Value(stringValue: e.value)),
        ],
      ),
    );

    Future<Room> announceChange([
      pb.RoomChangeAction action =
          pb.RoomChangeAction.ROOM_CHANGE_ACTION_UPDATED,
    ]) async {
      await engine.handleStreamResponse(
        _event(
          pb.RoomEvent(
            id: 'change',
            roomId: 'g',
            type: pb.RoomEventType.ROOM_EVENT_TYPE_SYSTEM,
            payload: pb.Payload(
              roomChange: pb.RoomChangeContent(action: action),
            ),
          ),
        ),
      );
      await refresher.whenIdle();
      return (await rooms.getRoomById('g'))!;
    }

    setUp(
      () => rooms.insertRoom(
        const Room(
          id: 'g',
          name: 'Old',
          type: 'group',
          metadata: {'historyBackwardCursor': 'mine'},
        ),
      ),
    );

    test('members get the new name and photo, and its removal', () async {
      server.serverRooms['g'] = group('New', {'avatarUrl': photo});
      final changed = await announceChange();
      expect((changed.name, changed.avatarUrl), ('New', photo));
      expect(changed.metadata!['historyBackwardCursor'], 'mine');
      expect((await rooms.getRoomsWithLastMessage()).single.avatarUrl, photo);

      server.serverRooms['g'] = group('New', {'avatarUrl': ''});
      expect((await announceChange()).avatarUrl, isEmpty);
    });

    test('members see a new role, whoever changed it', () async {
      server.serverRooms['g'] = group('New', {});
      await subs.createSubscription(
        id: 'sub-bot-g',
        roomId: 'g',
        profileId: _overdo,
        role: 'member',
      );
      await announceChange(pb.RoomChangeAction.ROOM_CHANGE_ACTION_ROLE_CHANGED);
      expect((await subs.getMembersForRoom('g')).single.role, 'owner');
    });

    test('a new member gets the photo with the group', () async {
      server.serverRooms['g2'] = group('Two', {'avatarUrl': photo})..id = 'g2';
      await refresher.refreshRoom('g2');
      expect((await rooms.getRoomById('g2'))!.avatarUrl, photo);
    });

    test(
      'a photo on another site and marks of this device are ignored',
      () async {
        server.serverRooms['g'] = group('New', {
          'avatarUrl': 'https://elsewhere.test/track.png',
          'left': 'true',
          'deleted': 'true',
        });
        final changed = await announceChange();
        expect(changed.avatarUrl, isEmpty);
        expect(changed.metadata, isNot(contains('left')));
        expect(changed.metadata, isNot(contains('deleted')));
      },
    );

    test('only a replaced photo is marked for deletion', () async {
      final jobs = PendingJobRepository(db);
      final runtime = _Runtime();
      final service = RoomService(
        rooms,
        jobs,
        pb.ChatServiceClient(server),
        db,
        subs,
        RoomSyncManager(runtime, subs),
        runtime,
      );
      for (final url in [photo, photo, '']) {
        await service.updateRoom(roomId: 'g', metadata: {'avatarUrl': url});
      }
      final payloads = (await jobs.getPendingJobs()).map((j) => j.payload);
      expect(payloads.map((p) => p['replacedAvatarUrl']), [null, null, photo]);
    });

    test('a change announced during a fetch is fetched too', () async {
      server.serverRooms['g'] = group('First', {});
      server.roomGate = Completer();
      final first = refresher.refreshDetails('g');
      await Future<void>.delayed(const Duration(milliseconds: 20));
      unawaited(refresher.refreshDetails('g'));
      unawaited(refresher.refreshDetails('g'));
      server.roomGate!.complete();
      await first;
      expect(server.roomFetches, 2);
    });
  });

  test(
    'completing a stub sets type and name once, keeping a given name',
    () async {
      await db.into(db.rooms).insert(RoomsCompanion.insert(id: 'a'));
      await db
          .into(db.rooms)
          .insert(RoomsCompanion.insert(id: 'b', name: const Value('Mine')));
      await rooms.completeStubRoom(id: 'a', type: 'bot', name: 'Overdo');
      await rooms.completeStubRoom(id: 'b', type: 'bot', name: 'Other');
      await rooms.completeStubRoom(id: 'a', type: 'group', name: 'Changed');

      final a = (await rooms.getRoomById('a'))!;
      final b = (await rooms.getRoomById('b'))!;
      expect((a.type, a.name), ('bot', 'Overdo'));
      expect((b.type, b.name), ('bot', 'Mine'));
    },
  );
}
