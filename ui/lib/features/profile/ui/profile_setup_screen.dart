import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:material_ui/material_ui.dart';

import '../../../app/router.dart';
import '../../onboarding/data/onboarding_repository.dart';

/// The shared profile setup, as the last step of chat's onboarding.
class ProfileSetupScreen extends ConsumerWidget {
  const ProfileSetupScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) => MyProfileSetupScreen(
    photoReason: 'Add a profile photo so your contacts can recognize you',
    onDone: () async {
      await ref.read(onboardingRepositoryProvider).markProfileSetupComplete();
      // The redirect reads a cached flag: update it before navigating, or
      // the home route bounces us back to this screen.
      ref
          .read(authRouterRefreshListenableProvider)
          .setProfileSetupComplete(true);
      if (context.mounted) context.go('/');
    },
  );
}
