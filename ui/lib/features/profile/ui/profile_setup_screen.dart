import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:material_ui/material_ui.dart';

import '../../onboarding/data/onboarding_repository.dart';

/// The shared profile setup, as the last step of chat's onboarding.
class ProfileSetupScreen extends ConsumerWidget {
  const ProfileSetupScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) => MyProfileSetupScreen(
    photoReason: 'Add a profile photo so your contacts can recognize you',
    onDone: () async {
      await ref.read(onboardingRepositoryProvider).markProfileSetupComplete();
      if (context.mounted) context.go('/');
    },
  );
}
