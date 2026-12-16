import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:material_ui/material_ui.dart';
import 'package:url_launcher/url_launcher.dart';

import '../../../core/constants/stawi_links.dart';
import '../../auth/data/user_info_provider.dart';

/// Where account deletion requests go; also named in the privacy policy.
const accountDeletionEmail = 'privacy@stawi.org';

/// Asks for the account to be deleted, by an email the user sends.
///
/// The account spans services that have no deletion call yet, so a person
/// carries the request out. The dialog says so rather than claim it is done.
class DeleteAccountDialog extends ConsumerWidget {
  const DeleteAccountDialog({super.key});

  static Future<void> show(BuildContext context) => showDialog<void>(
    context: context,
    builder: (context) => const DeleteAccountDialog(),
  );

  @override
  Widget build(BuildContext context, WidgetRef ref) => AlertDialog(
    title: const Text('Delete account'),
    content: const Text(
      'We delete your profile, messages and files within 30 days of your '
      'request. This cannot be undone.\n\n'
      'Send the request from the next screen, or write to '
      '$accountDeletionEmail with the phone number or email you sign in with.',
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Cancel'),
      ),
      FilledButton(
        key: const Key('request-account-deletion'),
        style: FilledButton.styleFrom(backgroundColor: Colors.red.shade700),
        onPressed: () => _request(context, ref),
        child: const Text('Write request'),
      ),
    ],
  );

  Future<void> _request(BuildContext context, WidgetRef ref) async {
    final messenger = ScaffoldMessenger.of(context);
    final navigator = Navigator.of(context);
    final user = ref.read(userInfoProvider).value;
    final account = user?.phone ?? user?.email;
    final opened = await launchUrl(deletionRequestUri(account: account))
        .catchError((Object _) => false);
    if (opened) {
      navigator.pop();
      return;
    }
    messenger.showSnackBar(
      const SnackBar(
        content: Text('No email app found. Write to $accountDeletionEmail'),
      ),
    );
  }
}

/// The prefilled deletion request.
@visibleForTesting
Uri deletionRequestUri({String? account}) {
  final body = [
    'Please delete my Stawi account and its data.',
    if (account != null) 'Account: $account',
  ].join('\n');
  return mailTo(
    accountDeletionEmail,
    subject: 'Delete my Stawi account',
    body: body,
  );
}
