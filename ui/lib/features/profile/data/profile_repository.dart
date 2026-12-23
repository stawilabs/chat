import 'dart:convert';

import 'package:antinvestor_api_profile/antinvestor_api_profile.dart' as pb;
import 'package:antinvestor_ui_profile/my_profile.dart' show PublicImages;
import 'package:drift/drift.dart' as drift;
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../core/db/database.dart';
import '../../../core/logging/app_logger.dart';
import '../../../core/networking/api_config.dart';
import '../../../core/networking/client.dart';
import '../../auth/data/user_info_provider.dart';
import '../domain/user_status.dart';

/// Contact type enum for phone/email management
enum ContactType { email, phone }

/// Result of a profile update operation
class ProfileUpdateResult {
  const ProfileUpdateResult._({required this.success, this.errorMessage});

  factory ProfileUpdateResult.success() =>
      const ProfileUpdateResult._(success: true);

  factory ProfileUpdateResult.failure(String message) =>
      ProfileUpdateResult._(success: false, errorMessage: message);

  final bool success;
  final String? errorMessage;
}

/// Contact info for display in UI
class ContactInfo {
  const ContactInfo({
    required this.id,
    required this.type,
    required this.value,
    this.isVerified = false,
    this.isPrimary = false,
  });

  final String id;
  final ContactType type;
  final String value;
  final bool isVerified;
  final bool isPrimary;
}

/// Repository for managing user profile data
class ProfileRepository {
  ProfileRepository(this._ref);

  final Ref _ref;

  /// Get the current user's profile from local database
  Future<Profile?> getCurrentProfile() async {
    final db = AppDatabase.instance;
    final userInfo = await _ref.read(userInfoProvider.future);
    if (userInfo?.id == null) return null;

    final query = db.select(db.profiles)
      ..where((t) => t.id.equals(userInfo!.id!));

    return query.getSingleOrNull();
  }

  /// Get the bio from the current profile's metadata
  Future<String?> getCurrentBio() async {
    final profile = await getCurrentProfile();
    if (profile?.metadata == null || profile!.metadata!.isEmpty) {
      return null;
    }

    try {
      final metadataMap = jsonDecode(profile.metadata!) as Map<String, dynamic>;
      return metadataMap['bio'] as String?;
    } catch (_) {
      return null;
    }
  }

  /// Update the user's bio/about text
  Future<ProfileUpdateResult> updateBio(String bio) async {
    try {
      final profileClient = await _ref.read(profileClientProvider.future);
      final userInfo = await _ref.read(userInfoProvider.future);

      if (userInfo?.id == null) {
        return ProfileUpdateResult.failure('User not authenticated');
      }

      final properties = pb.Struct()
        ..fields['bio'] = (pb.Value()..stringValue = bio);

      final request = pb.UpdateRequest(
        id: userInfo!.id,
        properties: properties,
      );

      await profileClient.stub.update(request);

      // Update local database metadata
      await _updateLocalProfile(bio: bio);

      AppLogger.info('Profile bio updated');
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error('Failed to update bio', error: e, stackTrace: stackTrace);
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Update the user's status
  ///
  /// [status] The new status to set
  /// [statusMessage] Optional custom status message (e.g., "In a meeting")
  Future<ProfileUpdateResult> updateStatus(
    UserStatus status, {
    String? statusMessage,
  }) async {
    try {
      final profileClient = await _ref.read(profileClientProvider.future);
      final userInfo = await _ref.read(userInfoProvider.future);

      if (userInfo?.id == null) {
        return ProfileUpdateResult.failure('User not authenticated');
      }

      final properties = pb.Struct()
        ..fields['status'] = (pb.Value()
          ..numberValue = status.value.toDouble());

      if (statusMessage != null) {
        properties.fields['status_message'] = (pb.Value()
          ..stringValue = statusMessage);
      }

      final request = pb.UpdateRequest(
        id: userInfo!.id,
        properties: properties,
      );

      await profileClient.stub.update(request);

      // Update local database
      await _updateLocalProfile(status: status, statusMessage: statusMessage);

      AppLogger.info(
        'Profile status updated',
        data: {'status': status.name, 'statusMessage': statusMessage},
      );
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to update status',
        error: e,
        stackTrace: stackTrace,
      );
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Get the current user's status
  Future<UserStatus> getCurrentStatus() async {
    final profile = await getCurrentProfile();
    if (profile == null) return UserStatus.offline;
    return UserStatus.fromValue(profile.status);
  }

  /// Get the current user's status message
  Future<String?> getCurrentStatusMessage() async {
    final profile = await getCurrentProfile();
    return profile?.statusMessage;
  }

  /// Clear the user's status message (keeps status)
  Future<ProfileUpdateResult> clearStatusMessage() async {
    final currentStatus = await getCurrentStatus();
    return updateStatus(currentStatus, statusMessage: '');
  }

  /// Verification id per contact, from the last code request.
  final Map<String, String> _verificationIds = {};

  /// Get the current user's own contacts (emails and phones).
  ///
  /// These are the contacts attached to the profile - not the roster, which
  /// is the person's address book. Verification applies to these.
  Future<List<ContactInfo>> getContacts() async {
    final user = await _ref.read(userInfoProvider.future);
    if (user == null || user.id == null) return [];
    final userId = user.id!;

    try {
      final client = await _ref.read(profileServiceClientProvider.future);
      final response = await client.getById(pb.GetByIdRequest(id: userId));
      if (response.hasData()) {
        final contacts = [
          for (final contact in response.data.contacts)
            if (contact.detail.trim().isNotEmpty)
              ContactInfo(
                id: contact.id,
                type: contact.type == pb.ContactType.MSISDN
                    ? ContactType.phone
                    : ContactType.email,
                value: contact.detail,
                isVerified: contact.verified,
              ),
        ];
        if (contacts.isNotEmpty) return _sortedContacts(contacts);
      }
    } catch (e, stackTrace) {
      AppLogger.warning(
        'Failed to load the profile contacts',
        error: e,
        stackTrace: stackTrace,
      );
    }

    // Offline or no contacts yet: show what sign-in already verified.
    return _sortedContacts([
      if (user.email != null && user.email!.isNotEmpty)
        ContactInfo(
          id: user.email!,
          type: ContactType.email,
          value: user.email!,
          isVerified: true,
        ),
      if (user.phone != null && user.phone!.isNotEmpty)
        ContactInfo(
          id: user.phone!,
          type: ContactType.phone,
          value: user.phone!,
          isVerified: true,
        ),
    ]);
  }

  /// Drops repeated details and lists verified ones first.
  List<ContactInfo> _sortedContacts(List<ContactInfo> contacts) {
    final seen = <String>{};
    final unique = <ContactInfo>[];
    for (final contact in contacts) {
      final key = '${contact.type.name}:${contact.value.toLowerCase()}';
      if (seen.add(key)) unique.add(contact);
    }
    unique.sort((a, b) {
      if (a.isVerified != b.isVerified) return a.isVerified ? -1 : 1;
      return a.value.toLowerCase().compareTo(b.value.toLowerCase());
    });
    return unique;
  }

  /// Add an email to the profile. The server also creates a verification.
  Future<ProfileUpdateResult> addEmail(String email) => _addContact(email);

  /// Add a phone number to the profile. The server also creates a verification.
  Future<ProfileUpdateResult> addPhone(String phone) => _addContact(phone);

  Future<ProfileUpdateResult> _addContact(String detail) async {
    try {
      final user = await _ref.read(userInfoProvider.future);
      if (user == null || user.id == null) {
        return ProfileUpdateResult.failure('User not authenticated');
      }

      final client = await _ref.read(profileServiceClientProvider.future);
      final response = await client.addContact(
        pb.AddContactRequest(id: user.id, contact: detail),
      );

      // Keep the verification the server created so the code the person
      // receives can be checked later.
      final verificationId = response.verificationId;
      if (verificationId.isNotEmpty) {
        for (final contact in response.data.contacts) {
          if (contact.detail == detail) {
            _verificationIds[contact.id] = verificationId;
          }
        }
      }

      AppLogger.info('Contact added to profile', data: {'contact': detail});
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to add contact',
        error: e,
        stackTrace: stackTrace,
      );
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Remove one of the profile's contacts by contact ID.
  Future<ProfileUpdateResult> removeContact(String contactId) async {
    try {
      final client = await _ref.read(profileServiceClientProvider.future);

      await client.removeContact(pb.RemoveContactRequest(id: contactId));
      _verificationIds.remove(contactId);

      AppLogger.info('Contact removed', data: {'contactId': contactId});
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to remove contact',
        error: e,
        stackTrace: stackTrace,
      );
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Send (or resend) a verification code for [contactId].
  Future<ProfileUpdateResult> startContactVerification(String contactId) async {
    try {
      final client = await _ref.read(profileServiceClientProvider.future);

      final response = await client.createContactVerification(
        pb.CreateContactVerificationRequest(
          id: _verificationIds[contactId] ?? '',
          contactId: contactId,
          durationToExpire: '10m',
        ),
      );
      _verificationIds[contactId] = response.id;

      AppLogger.info('Verification started', data: {'contactId': contactId});
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to start verification',
        error: e,
        stackTrace: stackTrace,
      );
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Check the code sent for [contactId].
  Future<ProfileUpdateResult> verifyContact(
    String contactId,
    String code,
  ) async {
    final verificationId = _verificationIds[contactId];
    if (verificationId == null) {
      return ProfileUpdateResult.failure(
        'Request a new verification code and try again',
      );
    }

    try {
      final client = await _ref.read(profileServiceClientProvider.future);

      final response = await client.checkVerification(
        pb.CheckVerificationRequest(id: verificationId, code: code),
      );

      if (!response.success) {
        return ProfileUpdateResult.failure(
          'Verification failed (attempt ${response.checkAttempts})',
        );
      }

      _verificationIds.remove(contactId);
      AppLogger.info('Contact verified', data: {'contactId': contactId});
      return ProfileUpdateResult.success();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to verify contact',
        error: e,
        stackTrace: stackTrace,
      );
      return ProfileUpdateResult.failure(e.toString());
    }
  }

  /// Stores a name or photo the shared profile flow has saved. An empty photo
  /// means it was removed.
  Future<void> saveLocally({String? name, String? avatarUrl}) =>
      _updateLocalProfile(name: name, avatarUrl: avatarUrl);

  /// Update local profile in database
  Future<void> _updateLocalProfile({
    String? name,
    String? avatarUrl,
    String? bio,
    UserStatus? status,
    String? statusMessage,
  }) async {
    final db = AppDatabase.instance;
    final userInfo = await _ref.read(userInfoProvider.future);

    if (userInfo?.id == null) return;

    // If bio is provided, we need to update the metadata field
    String? metadata;
    if (bio != null) {
      // Get existing profile to preserve other metadata
      final existingProfile = await getCurrentProfile();
      final existingMetadata = existingProfile?.metadata;

      var metadataMap = <String, dynamic>{};
      if (existingMetadata != null && existingMetadata.isNotEmpty) {
        try {
          metadataMap = jsonDecode(existingMetadata) as Map<String, dynamic>;
        } catch (_) {
          // Ignore parsing errors, start fresh
        }
      }
      metadataMap['bio'] = bio;
      metadata = jsonEncode(metadataMap);
    }

    final now = DateTime.now().millisecondsSinceEpoch;

    final companion = ProfilesCompanion(
      id: drift.Value(userInfo!.id!),
      name: name != null ? drift.Value(name) : const drift.Value.absent(),
      avatarUrl: avatarUrl != null
          ? drift.Value(avatarUrl)
          : const drift.Value.absent(),
      metadata: metadata != null
          ? drift.Value(metadata)
          : const drift.Value.absent(),
      status: status != null
          ? drift.Value(status.value)
          : const drift.Value.absent(),
      statusMessage: statusMessage != null
          ? drift.Value(statusMessage)
          : const drift.Value.absent(),
      statusUpdatedAt: status != null
          ? drift.Value(now)
          : const drift.Value.absent(),
      updatedAt: drift.Value(now),
    );

    await db.into(db.profiles).insertOnConflictUpdate(companion);
  }

  /// Sync profile from server to local database
  Future<void> syncProfile() async {
    try {
      final profileClient = await _ref.read(profileClientProvider.future);
      final userInfo = await _ref.read(userInfoProvider.future);

      if (userInfo?.id == null) return;

      final request = pb.GetByIdRequest(id: userInfo!.id);
      final response = await profileClient.stub.getById(request);

      if (response.hasData()) {
        final profile = response.data;
        final db = AppDatabase.instance;

        // Extract properties if available
        String? name;
        String? avatarUrl;
        String? bio;
        int? status;
        String? statusMessage;
        if (profile.hasProperties()) {
          final props = profile.properties;
          if (props.fields.containsKey('name')) {
            name = props.fields['name']?.stringValue;
          }
          if (props.fields.containsKey('avatar_url')) {
            avatarUrl = props.fields['avatar_url']?.stringValue;
            if (PublicImages.mediaId(ApiConfig.filesBaseUrl, avatarUrl) ==
                null) {
              // Removed: empty, so the sign-in picture does not come back.
              avatarUrl = '';
            }
          }
          if (props.fields.containsKey('bio')) {
            bio = props.fields['bio']?.stringValue;
          }
          if (props.fields.containsKey('status')) {
            status = props.fields['status']?.numberValue.toInt();
          }
          if (props.fields.containsKey('status_message')) {
            statusMessage = props.fields['status_message']?.stringValue;
          }
        }

        // Build metadata JSON if bio is present
        String? metadata;
        if (bio != null) {
          metadata = jsonEncode({'bio': bio});
        }

        final now = DateTime.now().millisecondsSinceEpoch;

        await db
            .into(db.profiles)
            .insertOnConflictUpdate(
              ProfilesCompanion(
                id: drift.Value(profile.id),
                name: drift.Value(name),
                avatarUrl: drift.Value(avatarUrl),
                metadata: metadata != null
                    ? drift.Value(metadata)
                    : const drift.Value.absent(),
                status: status != null
                    ? drift.Value(status)
                    : const drift.Value.absent(),
                statusMessage: statusMessage != null
                    ? drift.Value(statusMessage)
                    : const drift.Value.absent(),
                statusUpdatedAt: status != null
                    ? drift.Value(now)
                    : const drift.Value.absent(),
                updatedAt: drift.Value(now),
              ),
            );

        AppLogger.info('Profile synced from server');
      }
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to sync profile',
        error: e,
        stackTrace: stackTrace,
      );
    }
  }
}

/// Provider for ProfileRepository
final profileRepositoryProvider = Provider<ProfileRepository>((ref) {
  return ProfileRepository(ref);
});
