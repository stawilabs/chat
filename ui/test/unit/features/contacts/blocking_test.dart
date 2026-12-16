import 'package:antinvestor_api_profile/antinvestor_api_profile.dart'
    show ProfileServiceClient;
import 'package:connectrpc/connect.dart' show Transport;
import 'package:drift/drift.dart' hide isNull;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/db/database.dart';
import 'package:stawi/features/contacts/data/blocked_senders.dart';
import 'package:stawi/features/contacts/data/roster_repository.dart';
import 'package:stawi/features/contacts/services/block_service.dart';
import 'package:stawi/features/contacts/services/report_service.dart';

import '../../../test_helpers/test_database.dart';

/// These tests never call the server.
class _NoServer implements Transport {
  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  late AppDatabase db;
  late RosterRepository roster;
  late BlockService blocks;

  setUp(() async {
    db = createTestDatabase();
    roster = RosterRepository(ProfileServiceClient(_NoServer()), db);
    blocks = BlockService(db, roster);
    for (final (room, type) in [('dm', 'direct'), ('group', 'group')]) {
      await db
          .into(db.rooms)
          .insert(RoomsCompanion.insert(id: room, type: Value(type)));
      await db
          .into(db.roomSubscriptions)
          .insert(
            RoomSubscriptionsCompanion.insert(
              id: 'sub-$room',
              roomId: room,
              profileId: const Value('asha'),
              contactId: const Value('asha-phone'),
            ),
          );
    }
  });

  tearDown(() => db.close());

  Future<RosterEntry> syncAsha() => roster.createOrUpdateRosterEntry(
    contactDetail: '+256700000001',
    contactType: RosterContactType.msisdn,
    displayName: 'Asha',
    profileId: 'asha',
  );

  test('blocking someone who is not a contact stops their messages', () async {
    expect(await isBlockedSender(db, 'sub-dm'), isFalse);

    await blocks.blockUser('asha');

    expect(await blocks.isUserBlocked('asha'), isTrue);
    expect(await isBlockedSender(db, 'sub-dm'), isTrue);
    expect(await isBlockedSender(db, 'sub-group'), isTrue);
    expect(await isBlockedSender(db, 'sub-other'), isFalse);
    expect(await isBlockedDirectRoom(db, 'dm'), isTrue);
    expect(await isBlockedDirectRoom(db, 'group'), isFalse);

    await blocks.unblockUser('asha');
    expect(await isBlockedSender(db, 'sub-dm'), isFalse);
    expect(await db.select(db.roster).get(), isEmpty);
  });

  test('a contact sync does not lift a block', () async {
    final asha = await syncAsha();
    await roster.blockRosterEntry(asha.id);

    await syncAsha();

    expect(await isBlockedSender(db, 'sub-dm'), isTrue);
    expect(await blocks.getBlockedUsers(), hasLength(1));
  });

  test('a contact sync keeps the link to the contact\'s profile', () async {
    await syncAsha();
    await roster.createOrUpdateRosterEntry(
      contactDetail: '+256700000001',
      contactType: RosterContactType.msisdn,
      displayName: 'Asha K',
    );
    final row = await db.select(db.roster).getSingle();
    expect((row.profileId, row.displayName), ('asha', 'Asha K'));
  });

  test('the block list can lift a block on a non-contact', () async {
    await blocks.blockUser('asha');
    final blocked = (await blocks.getBlockedUsers()).single;
    await blocks.unblockUserByRosterId(blocked.id);
    expect(await blocks.isUserBlocked('asha'), isFalse);
  });

  test('a report names the person and the reason', () async {
    final report = await ReportService(db).submitReport(
      reportedUserId: 'asha',
      reason: ReportReason.spam,
      details: 'Sends ads',
    );
    final body = reportRequestUri(report).queryParameters['body'];
    expect(body, contains('User: asha'));
    expect(body, contains('Reason: Spam'));
    expect(body, contains('Details: Sends ads'));
  });
}
