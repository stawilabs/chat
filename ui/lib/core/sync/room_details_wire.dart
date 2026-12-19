import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../networking/api_config.dart';

/// What a group's members share about it, from the server's copy. The local
/// metadata also holds this device's own marks, such as having left, which
/// the server must not set.
Map<String, dynamic> roomDetailsFromWire(pb.Room room) {
  final fields = room.metadata.fields;
  final photo = fields['avatarUrl']?.stringValue;
  return {
    if (room.description.isNotEmpty) 'description': room.description,
    for (final key in const [
      'description',
      'editInfoPermission',
      'sendMessagesPermission',
      'addMembersPermission',
    ])
      if (fields[key]?.hasStringValue() ?? false) key: fields[key]!.stringValue,
    // Only our own pictures: one from another site would tell it who looked.
    'avatarUrl': PublicImages.mediaId(ApiConfig.filesBaseUrl, photo) == null
        ? ''
        : photo,
  };
}
