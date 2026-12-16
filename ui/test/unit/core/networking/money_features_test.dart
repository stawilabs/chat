import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi/app/router.dart';
import 'package:stawi/core/networking/api_config.dart';

void main() {
  tearDown(() => ApiConfig.debugMoneyFeaturesEnabled = null);

  for (final (enabled, landing) in [(true, 'money'), (false, 'home')]) {
    testWidgets('a money link opens $landing when money features are '
        '${enabled ? 'on' : 'off'}', (tester) async {
      ApiConfig.debugMoneyFeaturesEnabled = enabled;
      final router = GoRouter(
        initialLocation: '/money',
        routes: [
          GoRoute(path: '/', builder: (_, _) => const Text('home')),
          GoRoute(
            path: '/money',
            redirect: moneyRouteRedirect,
            builder: (_, _) => const Text('money'),
          ),
        ],
      );
      addTearDown(router.dispose);
      await tester.pumpWidget(MaterialApp.router(routerConfig: router));
      await tester.pumpAndSettle();
      expect(find.text(landing), findsOneWidget);
    });
  }
}
