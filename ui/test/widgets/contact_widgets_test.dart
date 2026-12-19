import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

void main() {
  group('Contact List Item Patterns', () {
    // Tests for common contact display patterns

    testWidgets('contact avatar with initials renders correctly', (
      WidgetTester tester,
    ) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: ListTile(
              leading: const CircleAvatar(child: Text('JD')),
              title: const Text('John Doe'),
              subtitle: const Text('+1 234 567 8900'),
              trailing: const Icon(Icons.check_circle, color: Colors.green),
              onTap: () {},
            ),
          ),
        ),
      );

      expect(find.text('JD'), findsOneWidget);
      expect(find.text('John Doe'), findsOneWidget);
      expect(find.text('+1 234 567 8900'), findsOneWidget);
      expect(find.byIcon(Icons.check_circle), findsOneWidget);
    });

    testWidgets('contact with verified badge', (WidgetTester tester) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: ListTile(
              leading: const CircleAvatar(child: Text('A')),
              title: const Row(
                children: [
                  Text('Alice Smith'),
                  SizedBox(width: 4),
                  Icon(Icons.verified, size: 16, color: Colors.blue),
                ],
              ),
              subtitle: const Text('alice@example.com'),
              onTap: () {},
            ),
          ),
        ),
      );

      expect(find.text('Alice Smith'), findsOneWidget);
      expect(find.byIcon(Icons.verified), findsOneWidget);
    });

    testWidgets('contact selection checkbox', (WidgetTester tester) async {
      var selected = false;

      await tester.pumpWidget(
        StatefulBuilder(
          builder: (context, setState) => MaterialApp(
            home: Scaffold(
              body: CheckboxListTile(
                secondary: const CircleAvatar(child: Text('B')),
                title: const Text('Bob Johnson'),
                value: selected,
                onChanged: (value) => setState(() => selected = value ?? false),
              ),
            ),
          ),
        ),
      );

      expect(find.text('Bob Johnson'), findsOneWidget);
      expect(find.byType(Checkbox), findsOneWidget);

      await tester.tap(find.byType(Checkbox));
      await tester.pump();

      // Checkbox should be checked
      final checkbox = tester.widget<Checkbox>(find.byType(Checkbox));
      expect(checkbox.value, isTrue);
    });

    testWidgets('contact with status indicator', (WidgetTester tester) async {
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: ListTile(
              leading: Stack(
                children: [
                  const CircleAvatar(child: Text('C')),
                  Positioned(
                    bottom: 0,
                    right: 0,
                    child: Container(
                      width: 12,
                      height: 12,
                      decoration: BoxDecoration(
                        color: Colors.green,
                        shape: BoxShape.circle,
                        border: Border.all(color: Colors.white, width: 2),
                      ),
                    ),
                  ),
                ],
              ),
              title: const Text('Carol Davis'),
              subtitle: const Text('Online'),
              onTap: () {},
            ),
          ),
        ),
      );

      expect(find.text('Carol Davis'), findsOneWidget);
      expect(find.text('Online'), findsOneWidget);
    });
  });
}
