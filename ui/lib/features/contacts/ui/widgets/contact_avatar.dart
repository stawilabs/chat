import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:material_ui/material_ui.dart';

/// A reusable avatar widget for contacts/profiles
class ContactAvatar extends StatelessWidget {
  const ContactAvatar({
    required this.displayName,
    this.avatarUrl,
    this.radius = 24,
    this.backgroundColor,
    this.foregroundColor,
    super.key,
  });

  final String displayName;
  final String? avatarUrl;
  final double radius;
  final Color? backgroundColor;
  final Color? foregroundColor;

  @override
  Widget build(BuildContext context) => CachedProfileAvatar(
    imageUrl: avatarUrl,
    name: displayName,
    radius: radius,
    backgroundColor: backgroundColor,
    foregroundColor: foregroundColor,
  );
}
