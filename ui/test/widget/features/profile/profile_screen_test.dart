import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi/core/db/database.dart';
import 'package:stawi/features/contacts/services/block_service.dart';
import 'package:stawi/features/profile/data/profile_providers.dart';
import 'package:stawi/features/profile/ui/profile_screen.dart';

void main() {
  for (final (name, photo, initials) in [
    ('Amina Okello', null, 'AO'),
    ('Amina Okello', '', 'AO'),
    ('', '', '?'),
  ]) {
    testWidgets('shows "$initials" for name "$name" and photo "$photo"', (
      tester,
    ) async {
      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            profileByIdProvider('p1').overrideWith(
              (ref) async =>
                  Profile(id: 'p1', name: name, avatarUrl: photo, status: 0),
            ),
            sharedRoomsProvider('p1').overrideWith((ref) async => []),
            isUserBlockedProviderProvider('p1')
                .overrideWith((ref) async => false),
          ],
          child: const MaterialApp(home: ProfileScreen(profileId: 'p1')),
        ),
      );
      await tester.pumpAndSettle();

      expect(tester.takeException(), isNull);
      expect(
        find.descendant(
          of: find.byType(CachedProfileAvatar),
          matching: find.text(initials),
        ),
        findsOneWidget,
      );
    });
  }
}
