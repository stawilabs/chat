import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:material_ui/material_ui.dart';

/// Picks or removes a group's photo. Nothing is uploaded or saved here.
class GroupPhotoPicker extends StatelessWidget {
  const GroupPhotoPicker({
    required this.groupName,
    required this.onPicked,
    required this.onRemove,
    super.key,
    this.photoUrl,
    this.selected,
    this.enabled = true,
    this.size = 120,
  });

  final String groupName;
  final void Function(PickedImage image) onPicked;
  final VoidCallback onRemove;
  final String? photoUrl;

  /// A picked photo that is not saved yet.
  final PickedImage? selected;
  final bool enabled;
  final double size;

  @override
  Widget build(BuildContext context) => Column(
    mainAxisSize: MainAxisSize.min,
    children: [
      ProfileImagePicker(
        label: 'Change group photo',
        name: groupName,
        currentImageUrl: photoUrl,
        selectedImage: selected,
        onImagePicked: onPicked,
        enabled: enabled,
        size: size,
      ),
      if (selected != null || (photoUrl?.isNotEmpty ?? false))
        TextButton(
          onPressed: enabled ? onRemove : null,
          style: TextButton.styleFrom(
            foregroundColor: Theme.of(context).colorScheme.error,
          ),
          child: const Text('Remove photo'),
        ),
    ],
  );
}
