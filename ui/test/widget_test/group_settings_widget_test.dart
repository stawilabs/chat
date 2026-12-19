import 'dart:convert';

import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi/features/profile/data/my_profile.dart';
import 'package:stawi/features/rooms/data/room_service.dart';
import 'package:stawi/features/rooms/domain/room.dart';
import 'package:stawi/features/rooms/ui/group_settings_screen.dart';

import '../test_helpers/test_helpers.dart';

class _Rooms extends Fake implements RoomService {
  final saved = <Map<String, dynamic>>[];

  @override
  Future<Room?> getRoomById(String roomId) async =>
      Room(id: roomId, name: 'Test Group', type: 'group');

  @override
  Future<List<Room>> getAllRooms() async => [];

  @override
  Future<Room> updateRoom({
    required String roomId,
    String? name,
    String? description,
    Map<String, dynamic>? metadata,
    bool logChanges = true,
  }) async {
    saved.add(metadata!);
    return Room(id: roomId, name: name!, type: 'group');
  }
}

class _Images extends Fake implements PublicImages {
  int uploads = 0;

  @override
  Future<String> upload(PickedImage image) async =>
      'https://photo/${++uploads}';
}

const _pixel =
    'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';

void main() {
  setUp(TestHelpers.resetMocks);

  testWidgets('a photo is uploaded on save, and removing it is saved too', (
    tester,
  ) async {
    final rooms = _Rooms();
    final images = _Images();
    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          ...TestHelpers.overrides,
          roomServiceProvider.overrideWith((ref) async => rooms),
          publicImagesProvider.overrideWithValue(images),
        ],
        child: const MaterialApp(
          home: GroupSettingsScreen(roomId: 'g', roomName: 'Test Group'),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('Remove photo'), findsNothing);

    tester
        .widget<ProfileImagePicker>(find.byType(ProfileImagePicker))
        .onImagePicked(
          PickedImage(bytes: base64Decode(_pixel), fileName: 'a.png'),
        );
    await tester.pump();
    // Nothing is uploaded for someone who then leaves without saving.
    expect(images.uploads, 0);

    await tester.tap(find.text('Save'));
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    expect(rooms.saved.single['avatarUrl'], 'https://photo/1');

    await tester.tap(find.text('Remove photo'));
    await tester.pump();
    await tester.tap(find.text('Save'));
    await tester.pump(const Duration(seconds: 1));
    expect(rooms.saved.last['avatarUrl'], '');
    expect(images.uploads, 1);
  });

  group('GroupSettingsScreen', () {
    testWidgets('displays group name field', (WidgetTester tester) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Should find a TextField for group name
      expect(find.byType(TextField), findsWidgets);

      // Should have text 'Test Group' as the initial value
      expect(find.text('Test Group'), findsWidgets);
    });

    testWidgets('displays group description field', (
      WidgetTester tester,
    ) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Should find the description hint text
      expect(find.text('Enter group description (optional)'), findsOneWidget);
    });

    testWidgets('displays permission dropdowns', (WidgetTester tester) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Should find the permission section titles
      expect(find.text('Who can edit group info'), findsOneWidget);
      expect(find.text('Who can send messages'), findsOneWidget);
      expect(find.text('Who can add members'), findsOneWidget);

      // Should find the dropdowns (DropdownButton)
      expect(find.byType(DropdownButton<String>), findsNWidgets(3));
    });

    testWidgets('name field enforces character limit', (
      WidgetTester tester,
    ) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Find the name text field (first TextField)
      final nameField = find.byType(TextField).first;

      // Enter a long name (100 characters is the limit)
      await tester.enterText(nameField, 'A' * 100);
      await tester.pump();

      // The counter should show 100/100
      expect(find.text('100/100'), findsOneWidget);
    });

    testWidgets('shows save button when changes are made', (
      WidgetTester tester,
    ) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Initially, save button should not be visible
      expect(find.text('Save'), findsNothing);

      // Find the name text field (first TextField) and change the text
      final nameField = find.byType(TextField).first;
      await tester.enterText(nameField, 'Updated Group Name');
      await tester.pump();

      // Now save button should be visible
      expect(find.text('Save'), findsOneWidget);
    });

    testWidgets('displays section headers', (WidgetTester tester) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Should find the section headers
      expect(find.text('Group Name'), findsOneWidget);
      expect(find.text('Group Description'), findsOneWidget);
      expect(find.text('Group Permissions'), findsOneWidget);
    });

    testWidgets('app bar displays correct title', (WidgetTester tester) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Should find the app bar title
      expect(find.text('Group Settings'), findsOneWidget);
    });

    testWidgets('dropdown shows options when tapped', (
      WidgetTester tester,
    ) async {
      await tester.pumpWidgetWithMocks(
        const MaterialApp(
          home: Scaffold(
            body: GroupSettingsScreen(
              roomId: 'test-room-123',
              roomName: 'Test Group',
            ),
          ),
        ),
      );

      await tester.pumpAndSettle();

      // Find the first dropdown and tap it
      final dropdown = find.byType(DropdownButton<String>).first;
      await tester.tap(dropdown);
      await tester.pumpAndSettle();

      // Should show dropdown options
      expect(find.text('Only admins'), findsWidgets);
      expect(find.text('All members'), findsWidgets);
    });
  });
}
