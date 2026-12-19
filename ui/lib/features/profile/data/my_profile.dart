import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/networking/api_config.dart';
import '../../../core/networking/client.dart';
import '../../auth/data/user_info_provider.dart';
import 'profile_repository.dart';

/// Pictures anyone may see, such as profile photos. They go up without what
/// the camera saved in the file.
final publicImagesProvider = Provider<PublicImages>(
  (ref) => PublicImages(
    client: () => ref.read(filesServiceClientProvider.future),
    filesUrl: ApiConfig.filesBaseUrl,
  ),
);

/// Connects the shared profile screens to chat's sign-in and local database.
final chatMyProfileRepositoryProvider = Provider<MyProfileRepository>((ref) {
  final local = ref.watch(profileRepositoryProvider);
  return MyProfileRepository(
    load: () async {
      final user = await ref.read(userInfoProvider.future);
      final id = user?.id;
      if (user == null || id == null) return null;
      // The sign-in details keep the old name and photo until the next
      // sign-in, so the local copy comes first.
      final saved = await local.getCurrentProfile();
      return MyProfile(
        id: id,
        name: saved?.name ?? user.displayName,
        // Empty once removed, so it does not fall back to the old one.
        photoUrl: saved?.avatarUrl ?? user.picture,
      );
    },
    profileClient: () => ref.read(profileServiceClientProvider.future),
    photos: ref.watch(publicImagesProvider),
    onSaved: (update) =>
        local.saveLocally(name: update.name, avatarUrl: update.photoUrl),
  );
});
