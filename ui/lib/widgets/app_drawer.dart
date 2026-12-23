import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:material_ui/material_ui.dart';

import 'package:url_launcher/url_launcher.dart';

import '../core/constants/stawi_links.dart';
import '../core/navigation/navigation_helper.dart';
import '../core/networking/api_config.dart';
import '../features/auth/data/auth_state_provider.dart';
import '../features/profile/data/current_identity.dart';

class AppDrawer extends ConsumerWidget {
  const AppDrawer({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final identity = ref.watch(currentIdentityProvider);
    final theme = Theme.of(context);

    return Drawer(
      child: Column(
        children: [
          // Header with user profile
          _buildHeader(context, theme, identity),

          const Divider(height: 1),

          // Menu items
          Expanded(
            child: ListView(
              padding: EdgeInsets.zero,
              children: [
                if (ApiConfig.moneyFeaturesEnabled)
                  ListTile(
                    key: const Key('drawer-my-money'),
                    leading: const Icon(Icons.account_balance_wallet_outlined),
                    title: const Text('My money'),
                    onTap: () {
                      Navigator.pop(context);
                      NavigationHelper.navigateToMyMoney(context);
                    },
                  ),
                ListTile(
                  leading: const Icon(Icons.settings_outlined),
                  title: const Text('Settings'),
                  onTap: () {
                    Navigator.pop(context);
                    context.go('/settings');
                  },
                ),
                ListTile(
                  leading: const Icon(Icons.help_outline),
                  title: const Text('Help & Support'),
                  onTap: () async {
                    final messenger = ScaffoldMessenger.of(context);
                    Navigator.pop(context);
                    final opened = await launchUrl(
                      mailTo(supportEmail, subject: 'Help with Stawi'),
                    ).catchError((Object _) => false);
                    if (!opened) {
                      messenger.showSnackBar(
                        const SnackBar(content: Text('Write to $supportEmail')),
                      );
                    }
                  },
                ),
                ListTile(
                  leading: const Icon(Icons.info_outline),
                  title: const Text('About'),
                  onTap: () {
                    Navigator.pop(context);
                    _showAboutDialog(context);
                  },
                ),
              ],
            ),
          ),

          // Bottom section with logout
          const Divider(height: 1),
          _buildBottomSection(context, ref, theme, identity),
        ],
      ),
    );
  }

  Widget _buildHeader(
    BuildContext context,
    ThemeData theme,
    CurrentIdentity? identity,
  ) => Container(
    width: double.infinity,
    padding: EdgeInsets.only(
      top: MediaQuery.of(context).padding.top + 24,
      bottom: 24,
      left: 20,
      right: 20,
    ),
    decoration: BoxDecoration(color: theme.colorScheme.primaryContainer),
    child: identity == null
        ? const Center(child: CircularProgressIndicator())
        : Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              // Profile avatar, kept on disk so it also shows offline.
              CachedProfileAvatar(
                radius: 36,
                imageUrl: identity.avatarUrl,
                name: identity.name,
                backgroundColor: theme.colorScheme.primary,
                foregroundColor: theme.colorScheme.onPrimary,
              ),
              const SizedBox(height: 16),

              // User name
              Text(
                identity.name.isNotEmpty ? identity.name : 'Account',
                style: theme.textTheme.titleLarge?.copyWith(
                  fontWeight: FontWeight.w600,
                  color: theme.colorScheme.onPrimaryContainer,
                ),
              ),

              // User email/phone
              if (identity.email != null || identity.phone != null) ...[
                const SizedBox(height: 4),
                Text(
                  identity.email ?? identity.phone ?? '',
                  style: theme.textTheme.bodyMedium?.copyWith(
                    color: theme.colorScheme.onPrimaryContainer.withValues(
                      alpha: 0.7,
                    ),
                  ),
                ),
              ],
            ],
          ),
  );

  Widget _buildBottomSection(
    BuildContext context,
    WidgetRef ref,
    ThemeData theme,
    CurrentIdentity? identity,
  ) => SafeArea(
    child: Padding(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 8),
      child: Column(
        children: [
          // Logged in info
          if (identity != null && identity.name.isNotEmpty)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
              child: Row(
                children: [
                  Icon(
                    Icons.verified_user_outlined,
                    size: 16,
                    color: theme.colorScheme.outline,
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      'Logged in as ${identity.name}',
                      style: theme.textTheme.bodySmall?.copyWith(
                        color: theme.colorScheme.outline,
                      ),
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                ],
              ),
            ),

          // Logout button
          ListTile(
            leading: Icon(Icons.logout, color: theme.colorScheme.error),
            title: Text(
              'Logout',
              style: TextStyle(
                color: theme.colorScheme.error,
                fontWeight: FontWeight.w500,
              ),
            ),
            shape: RoundedRectangleBorder(
              borderRadius: BorderRadius.circular(12),
            ),
            onTap: () => _handleLogout(context, ref),
          ),
        ],
      ),
    ),
  );

  Future<void> _handleLogout(BuildContext context, WidgetRef ref) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Logout'),
        content: const Text('Are you sure you want to logout?'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(context).pop(true),
            child: const Text('Logout'),
          ),
        ],
      ),
    );

    if ((confirmed ?? false) && context.mounted) {
      Navigator.of(context).pop(); // Close drawer
      await ref.read(authStateProvider.notifier).logout();
    }
  }

  void _showAboutDialog(BuildContext context) {
    showAboutDialog(
      context: context,
      applicationName: 'Chat',
      applicationVersion: '1.0.0',
      applicationIcon: const FlutterLogo(size: 48),
      children: [const Text('A secure messaging application.')],
    );
  }
}
