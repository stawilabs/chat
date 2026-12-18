import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi/core/networking/api_config.dart';
import 'package:stawi/features/contacts/data/roster_repository.dart';
import 'package:stawi/features/contacts/services/contact_service.dart';
import 'package:stawi/features/overdo/overdo_entry.dart';
import 'package:stawi/features/rooms/ui/group_details_screen.dart';
import 'package:stawi/features/rooms/ui/new_chat_screen.dart';

void main() {
  RosterEntry contact(String id, String name) => RosterEntry(
    id: id,
    contactId: 'c-$id',
    profileId: 'p-$id',
    contactType: RosterContactType.msisdn,
    contactDetail: '+25670000000$id',
    displayName: name,
  );

  Future<void> pump(WidgetTester tester, {OverdoFlow? overdo}) async {
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          if (overdo != null) overdoFlowProvider.overrideWithValue(overdo),
          contactPermissionGrantedProvider.overrideWith((ref) async => true),
          rosterStreamProvider.overrideWith(
            (ref) =>
                Stream.value([contact('1', 'Amina'), contact('2', 'Baraka')]),
          ),
        ],
        child: const MaterialApp(home: NewChatScreen()),
      ),
    );
    await tester.pumpAndSettle();
  }

  testWidgets('a group can be made with one other person', (tester) async {
    await pump(tester);
    expect(find.byKey(const Key('new-chat-create-group')), findsNothing);
    await tester.tap(find.text('Amina'));
    await tester.pumpAndSettle();
    // One contact: a direct chat, or a two-person group (a Stawi room needs
    // a group).
    expect(find.text('Chat'), findsOneWidget);
    expect(find.byKey(const Key('new-chat-create-group')), findsOneWidget);
    await tester.tap(find.byKey(const Key('new-chat-create-group')));
    await tester.pumpAndSettle();
    final details = tester.widget<GroupDetailsScreen>(
      find.byType(GroupDetailsScreen),
    );
    expect(details.selectedContacts.map((c) => c.displayName), ['Amina']);
  });

  group('the Overdo entry', () {
    tearDown(() => ApiConfig.debugOverdoBotProfileId = null);

    testWidgets('is hidden when Overdo is not configured', (tester) async {
      await pump(tester);
      expect(find.byKey(const Key('new-chat-overdo')), findsNothing);
    });

    testWidgets('a double tap starts one flow; the tile is busy, then idle', (
      tester,
    ) async {
      ApiConfig.debugOverdoBotProfileId = 'overdo-profile';
      var started = 0;
      final finish = Completer<void>();
      await pump(
        tester,
        overdo: ({required open, required notify, required isCancelled}) {
          started++;
          return finish.future;
        },
      );

      final tile = find.byKey(const Key('new-chat-overdo'));
      expect(tile, findsOneWidget);
      await tester.tap(tile);
      await tester.pump();
      await tester.tap(tile, warnIfMissed: false);
      await tester.pump();

      expect(started, 1);
      expect(
        find.descendant(
          of: tile,
          matching: find.byType(CircularProgressIndicator),
        ),
        findsOneWidget,
        reason: 'busy while the flow runs',
      );

      finish.complete();
      await tester.pumpAndSettle();

      expect(
        find.descendant(
          of: tile,
          matching: find.byType(CircularProgressIndicator),
        ),
        findsNothing,
        reason: 'idle again',
      );
      await tester.tap(tile);
      await tester.pump();
      expect(started, 2, reason: 'usable again after it finished');
    });
  });
}
