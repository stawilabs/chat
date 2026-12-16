import 'package:drift/drift.dart';

import '../../../core/db/database.dart';

/// Prefix of the roster row that records a block on someone who is not in the
/// user's contacts.
const blockedMarkerPrefix = 'blocked_';

/// Whether the room member [subscriptionId] is someone the user blocked.
Future<bool> isBlockedSender(AppDatabase db, String subscriptionId) =>
    _hasBlocked(db, db.roomSubscriptions.id.equals(subscriptionId));

/// Whether [roomId] is a direct chat with someone the user blocked.
Future<bool> isBlockedDirectRoom(AppDatabase db, String roomId) async {
  final room = await (db.select(
    db.rooms,
  )..where((t) => t.id.equals(roomId))).getSingleOrNull();
  if (room == null || room.type != 'direct') return false;
  return _hasBlocked(db, db.roomSubscriptions.roomId.equals(roomId));
}

Future<bool> _hasBlocked(AppDatabase db, Expression<bool> members) async {
  final query =
      db.select(db.roomSubscriptions).join([
          innerJoin(
            db.roster,
            db.roster.isBlocked &
                (db.roster.profileId.equalsExp(db.roomSubscriptions.profileId) |
                    db.roster.contactId.equalsExp(
                      db.roomSubscriptions.contactId,
                    )),
          ),
        ])
        ..where(members)
        ..limit(1);
  return (await query.get()).isNotEmpty;
}
