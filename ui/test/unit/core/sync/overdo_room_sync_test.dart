import 'dart:typed_data';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/crypto/e2e_encryption_service.dart';
import 'package:stawi/core/db/database.dart' hide Room;
import 'package:stawi/core/settings/settings_service.dart';
import 'package:stawi/core/sync/pending_job_repository.dart';
import 'package:stawi/core/sync/sync_engine.dart';
import 'package:stawi/features/messages/data/message_repository.dart';
import 'package:stawi/features/messages/data/read_receipt_repository.dart';
import 'package:stawi/features/overdo/overdo_entry.dart';
import 'package:stawi/features/rooms/data/room_refresher.dart';
import 'package:stawi/features/rooms/data/room_repository.dart';
import 'package:stawi/features/rooms/data/room_subscription_repository.dart';
import 'package:stawi/features/rooms/data/room_subscription_service.dart';
import 'package:stawi/features/rooms/data/room_sync_manager.dart';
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

  @override
  Future<connect.UnaryResponse<I, O>> unary<I extends Object, O extends Object>(
    connect.Spec<I, O> spec,
    I input, [
    connect.CallOptions? options,
  ]) async {
    if (input is! pb.SearchRoomSubscriptionsRequest) {
      throw UnimplementedError(spec.procedure);
    }
    memberFetches++;
    final out = pb.SearchRoomSubscriptionsResponse(
      roomId: input.roomId,
      members: [
        pb.RoomSubscription(
          id: 'sub-bot',
          roomId: input.roomId,
          member: pb.ContactLink(profileId: _overdo),
          roles: ['owner'],
        ),
        pb.RoomSubscription(
          id: 'sub-me',
          roomId: input.roomId,
          member: pb.ContactLink(profileId: 'me', contactId: 'my-contact'),
          roles: ['member'],
        ),
      ],
    );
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
    roomFetches++;
    final out = pb.SearchRoomsResponse(
      data: [
        pb.Room(id: _room, name: 'Overdo', type: pb.RoomType.ROOM_TYPE_BOT),
      ],
    );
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
          targetSubscriptionIds: ['sub-bot', 'sub-me'],
        ),
      ),
    ),
  ),
  _event(
    pb.RoomEvent(
      id: 'e2',
      roomId: _room,
      subscriptionId: 'sub-bot',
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
  tearDown(() => db.close());

  OverdoEntry entry() => OverdoEntry(
    botProfileId: _overdo,
    apiBase: 'https://api.test/overdo',
    rooms: rooms,
    subscriptions: subs,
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
    await subs.createSubscription(id: 'sub-bot', roomId: _room);
    await subs.createSubscription(id: 'sub-me', roomId: _room);

    final e = OverdoEntry(
      botProfileId: _overdo,
      apiBase: 'https://api.test/overdo',
      rooms: rooms,
      subscriptions: subs,
      send: (path, {method = 'GET', headers, body, timeout}) async =>
          throw StateError('start must not be needed'),
      timezone: () async => 'UTC',
      open: (id, name) async => opened.add(id),
      notify: (_) {},
      refresh: () => refresher.refresh(force: true),
    );
    await e.openOverdo();

    expect(opened, [_room]);
  });

  test(
    'a member sync fills in an id-only subscription, never blanks it',
    () async {
      await subs.createSubscription(id: 'sub-bot', roomId: _room);
      expect(await subs.getMembersForRoom(_room), hasLength(1));

      await subs.createSubscription(
        id: 'sub-bot',
        roomId: _room,
        profileId: _overdo,
        role: 'owner',
      );
      // A later, emptier announcement changes nothing.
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
}
