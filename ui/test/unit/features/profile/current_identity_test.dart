import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/features/auth/data/user_info_provider.dart';
import 'package:stawi/features/profile/data/current_identity.dart';

void main() {
  /// A container whose profile and sign-in providers have resolved.
  Future<ProviderContainer> resolved({
    MyProfile? profile,
    UserInfo? user,
  }) async {
    final container = ProviderContainer(
      overrides: [
        myProfileProvider.overrideWith((ref) async => profile),
        userInfoProvider.overrideWith((ref) async => user),
      ],
    );
    addTearDown(container.dispose);
    // Keep the auto-dispose providers alive while their futures resolve.
    container.listen(myProfileProvider, (_, _) {});
    container.listen(userInfoProvider, (_, _) {});
    await container.read(myProfileProvider.future);
    await container.read(userInfoProvider.future);
    return container;
  }

  test('prefers the saved profile over sign-in claims', () async {
    final container = await resolved(
      profile: const MyProfile(
        id: 'me',
        name: 'Amina W',
        photoUrl: 'https://files.example/avatar',
      ),
      user: const UserInfo(
        id: 'me',
        name: 'Amina',
        email: 'amina@example.com',
        picture: 'https://idp.example/photo',
      ),
    );

    final identity = container.read(currentIdentityProvider);
    expect(identity?.name, 'Amina W');
    expect(identity?.avatarUrl, 'https://files.example/avatar');
    expect(identity?.email, 'amina@example.com');
  });

  test('falls back to sign-in when nothing is saved', () async {
    final container = await resolved(
      user: const UserInfo(
        id: 'me',
        name: 'Amina',
        email: 'amina@example.com',
        picture: 'https://idp.example/photo',
      ),
    );

    final identity = container.read(currentIdentityProvider);
    expect(identity?.name, 'Amina');
    expect(identity?.avatarUrl, 'https://idp.example/photo');
  });

  test('uses a contact when no name is known', () async {
    final container = await resolved(
      user: const UserInfo(id: 'me', email: 'amina@example.com'),
    );

    expect(container.read(currentIdentityProvider)?.name, 'amina@example.com');
  });
}
