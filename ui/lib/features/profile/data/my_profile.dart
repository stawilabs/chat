import 'dart:async';

import 'package:antinvestor_api_profile/antinvestor_api_profile.dart' as pb;
import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_cache_manager/flutter_cache_manager.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/logging/app_logger.dart';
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

/// Copies [url] into the disk cache that [CachedProfileAvatar] reads, so the
/// photo also shows when the device is offline. Best effort.
void _warmAvatar(String? url) {
  if (url == null || !url.startsWith('http')) return;
  unawaited(
    DefaultCacheManager()
        .getSingleFile(url)
        .then(
          (_) {},
          onError: (Object error) {
            AppLogger.debug('Could not cache the profile photo: $error');
          },
        ),
  );
}

/// First value that is not null, empty or whitespace.
String? _firstNonEmpty(Iterable<String?> values) {
  for (final value in values) {
    if (value != null && value.trim().isNotEmpty) return value;
  }
  return null;
}

/// Connects the shared profile screens to chat's sign-in and local database.
final chatMyProfileRepositoryProvider = Provider<MyProfileRepository>((ref) {
  final local = ref.watch(profileRepositoryProvider);
  return _ReportingMyProfileRepository(
    load: () async {
      final user = await ref.read(userInfoProvider.future);
      final id = user?.id;
      if (user == null || id == null) return null;
      // The sign-in details keep the old name and photo until the next
      // sign-in, so the local copy comes first.
      final saved = await local.getCurrentProfile();

      // The server copy is the same on every device; the local row and the
      // ID token can both be stale. Best effort: offline keeps what we have.
      String? serverName;
      String? serverAvatar;
      try {
        final client = await ref.read(profileServiceClientProvider.future);
        final response = await client.getById(pb.GetByIdRequest(id: id));
        if (response.hasData() && response.data.hasProperties()) {
          final fields = response.data.properties.fields;
          serverName = fields['name']?.stringValue;
          serverAvatar = fields['avatar_url']?.stringValue;
        }
      } catch (e) {
        AppLogger.debug('Could not load the server profile for setup: $e');
      }

      // A blank stored name must not hide the name from sign-in.
      final name =
          _firstNonEmpty([saved?.name, serverName, user.displayName]) ??
          user.displayName;

      // An empty saved avatar means it was removed, so it must not fall back
      // to the old ID-token picture. A missing local row may use the server.
      final avatar = saved?.avatarUrl != null
          ? _firstNonEmpty([saved!.avatarUrl])
          : _firstNonEmpty([serverAvatar, user.picture]);

      _warmAvatar(avatar);
      return MyProfile(id: id, name: name, photoUrl: avatar);
    },
    profileClient: () => ref.read(profileServiceClientProvider.future),
    photos: ref.watch(publicImagesProvider),
    onSaved: (update) {
      _warmAvatar(update.photoUrl);
      return local.saveLocally(name: update.name, avatarUrl: update.photoUrl);
    },
  );
});

/// The shared setup screen turns every failure into one connection message.
/// Report the real error (code, message, stack) before it gets there, so the
/// cause is visible in the logs instead of guessed at.
class _ReportingMyProfileRepository extends MyProfileRepository {
  _ReportingMyProfileRepository({
    required super.load,
    required super.photos,
    required super.profileClient,
    super.onSaved,
  });

  @override
  Future<void> save({
    String? name,
    PickedImage? photo,
    bool removePhoto = false,
  }) async {
    try {
      await super.save(name: name, photo: photo, removePhoto: removePhoto);
    } catch (error, stackTrace) {
      AppLogger.error(
        'Saving the profile photo failed',
        error: error,
        stackTrace: stackTrace,
      );
      rethrow;
    }
  }
}
