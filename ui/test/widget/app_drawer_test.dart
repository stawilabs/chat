import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi/core/networking/api_config.dart';
import 'package:stawi/features/auth/data/user_info_provider.dart';
import 'package:stawi/widgets/app_drawer.dart';

void main() {
  tearDown(() => ApiConfig.debugMoneyFeaturesEnabled = null);

  for (final enabled in [true, false]) {
    testWidgets('the menu ${enabled ? 'offers' : 'hides'} My money when money '
        'features are ${enabled ? 'on' : 'off'}', (tester) async {
      ApiConfig.debugMoneyFeaturesEnabled = enabled;
      await tester.pumpWidget(
        ProviderScope(
          overrides: [userInfoProvider.overrideWith((ref) async => null)],
          child: const MaterialApp(home: AppDrawer()),
        ),
      );
      await tester.pump();
      expect(find.text('My money'), enabled ? findsOneWidget : findsNothing);
      expect(find.text('Settings'), findsOneWidget);
    });
  }
}
