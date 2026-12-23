import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../auth/data/user_info_provider.dart';

/// The signed-in person as the UI should show them.
class CurrentIdentity {
  const CurrentIdentity({
    required this.name,
    this.avatarUrl,
    this.email,
    this.phone,
  });

  /// Best known display name. Empty only when nothing at all is known.
  final String name;
  final String? avatarUrl;
  final String? email;
  final String? phone;
}

String? _firstNonEmpty(Iterable<String?> values) {
  for (final value in values) {
    if (value != null && value.trim().isNotEmpty) return value.trim();
  }
  return null;
}

/// One identity for every screen.
///
/// The saved profile comes first: it merges the local row, the profile server
/// and the ID token (see chatMyProfileRepositoryProvider). Sign-in claims
/// fill the gaps, so a screen never shows "User" or a letter when a real name
/// or photo is known somewhere.
final currentIdentityProvider = Provider<CurrentIdentity?>((ref) {
  final profile = ref.watch(myProfileProvider).value;
  final user = ref.watch(userInfoProvider).value;
  if (profile == null && user == null) return null;

  final email = _firstNonEmpty([user?.email]);
  final phone = _firstNonEmpty([user?.phone]);
  final name = _firstNonEmpty([profile?.name, user?.name, email, phone]);

  return CurrentIdentity(
    name: name ?? '',
    avatarUrl: _firstNonEmpty([profile?.photoUrl, user?.picture]),
    email: email,
    phone: phone,
  );
});
