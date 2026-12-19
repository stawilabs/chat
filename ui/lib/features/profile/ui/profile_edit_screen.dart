import 'package:antinvestor_ui_profile/my_profile.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:material_ui/material_ui.dart';

import '../../../core/logging/app_logger.dart';
import '../../../core/navigation/navigation_helper.dart';
import '../../../core/theme/app_theme.dart';
import '../data/profile_repository.dart';
import '../domain/user_status.dart';

/// The shared profile editor with chat's own fields: about, status and
/// contacts.
class ProfileEditScreen extends ConsumerStatefulWidget {
  const ProfileEditScreen({super.key});

  @override
  ConsumerState<ProfileEditScreen> createState() => _ProfileEditScreenState();
}

class _ProfileEditScreenState extends ConsumerState<ProfileEditScreen> {
  final _bioController = TextEditingController();
  final _statusMessageController = TextEditingController();

  bool _isSaving = false;
  List<ContactInfo> _contacts = [];
  UserStatus _currentStatus = UserStatus.offline;
  String? _originalStatusMessage;

  @override
  void initState() {
    super.initState();
    _loadProfile();
  }

  @override
  void dispose() {
    _bioController.dispose();
    _statusMessageController.dispose();
    super.dispose();
  }

  Future<void> _loadProfile() async {
    try {
      final profileRepo = ref.read(profileRepositoryProvider);

      // Load bio from local profile metadata
      final bio = await profileRepo.getCurrentBio();
      if (bio != null) {
        _bioController.text = bio;
      }

      // Load status
      _currentStatus = await profileRepo.getCurrentStatus();
      final statusMessage = await profileRepo.getCurrentStatusMessage();
      if (statusMessage != null) {
        _statusMessageController.text = statusMessage;
        _originalStatusMessage = statusMessage;
      }

      // Load contacts
      _contacts = await profileRepo.getContacts();
    } catch (e, stackTrace) {
      AppLogger.error(
        'Failed to load profile',
        error: e,
        stackTrace: stackTrace,
      );
      if (mounted) {
        _showError('Failed to load profile. Please try again.');
      }
    } finally {
      if (mounted) {
        setState(() {});
      }
    }
  }

  Future<void> _saveExtras() async {
    final profileRepo = ref.read(profileRepositoryProvider);
    await _updateBio(profileRepo);
    await _updateStatus(profileRepo);
  }

  Future<void> _updateBio(ProfileRepository profileRepo) async {
    if (_bioController.text.isNotEmpty) {
      final result = await profileRepo.updateBio(_bioController.text);
      if (!result.success) {
        throw StateError(result.errorMessage ?? 'Could not save the bio');
      }
    }
  }

  Future<void> _updateStatus(ProfileRepository profileRepo) async {
    final currentStatusMessage = _statusMessageController.text.trim();
    final hasStatusChanged =
        _currentStatus != UserStatus.offline ||
        currentStatusMessage != (_originalStatusMessage ?? '');

    if (hasStatusChanged) {
      final result = await profileRepo.updateStatus(
        _currentStatus,
        statusMessage: currentStatusMessage.isNotEmpty
            ? currentStatusMessage
            : null,
      );
      if (!result.success) {
        throw StateError(result.errorMessage ?? 'Could not save the status');
      }
    }
  }

  void _showError(String message) {
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(content: Text(message), backgroundColor: Colors.red),
    );
  }

  void _showAddEmailDialog() {
    final controller = TextEditingController();

    showDialog(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Add Email'),
        content: TextField(
          controller: controller,
          keyboardType: TextInputType.emailAddress,
          decoration: const InputDecoration(
            labelText: 'Email Address',
            hintText: 'example@email.com',
          ),
          autofocus: true,
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('Cancel'),
          ),
          TextButton(
            onPressed: () async {
              final email = controller.text.trim();
              if (email.isEmpty || !email.contains('@')) {
                return;
              }
              Navigator.pop(context);
              await _addEmail(email);
            },
            child: const Text('Add'),
          ),
        ],
      ),
    );
  }

  void _showAddPhoneDialog() {
    final controller = TextEditingController();

    showDialog(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Add Phone'),
        content: TextField(
          controller: controller,
          keyboardType: TextInputType.phone,
          decoration: const InputDecoration(
            labelText: 'Phone Number',
            hintText: '+1234567890',
          ),
          autofocus: true,
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('Cancel'),
          ),
          TextButton(
            onPressed: () async {
              final phone = controller.text.trim();
              if (phone.isEmpty) {
                return;
              }
              Navigator.pop(context);
              await _addPhone(phone);
            },
            child: const Text('Add'),
          ),
        ],
      ),
    );
  }

  Future<void> _addEmail(String email) async {
    setState(() => _isSaving = true);
    try {
      final profileRepo = ref.read(profileRepositoryProvider);
      final result = await profileRepo.addEmail(email);
      if (result.success) {
        await _loadProfile();
        if (mounted) {
          ScaffoldMessenger.of(context).showSnackBar(
            const SnackBar(content: Text('Email added successfully')),
          );
        }
      } else {
        _showError(result.errorMessage ?? 'Failed to add email');
      }
    } finally {
      if (mounted) {
        setState(() => _isSaving = false);
      }
    }
  }

  Future<void> _addPhone(String phone) async {
    setState(() => _isSaving = true);
    try {
      final profileRepo = ref.read(profileRepositoryProvider);
      final result = await profileRepo.addPhone(phone);
      if (result.success) {
        await _loadProfile();
        if (mounted) {
          ScaffoldMessenger.of(context).showSnackBar(
            const SnackBar(content: Text('Phone added successfully')),
          );
        }
      } else {
        _showError(result.errorMessage ?? 'Failed to add phone');
      }
    } finally {
      if (mounted) {
        setState(() => _isSaving = false);
      }
    }
  }

  Future<void> _removeContact(ContactInfo contact) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Remove Contact'),
        content: Text('Are you sure you want to remove ${contact.value}?'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('Cancel'),
          ),
          TextButton(
            onPressed: () => Navigator.pop(context, true),
            style: TextButton.styleFrom(foregroundColor: Colors.red),
            child: const Text('Remove'),
          ),
        ],
      ),
    );

    if (confirmed ?? false) {
      setState(() => _isSaving = true);
      try {
        final profileRepo = ref.read(profileRepositoryProvider);
        final result = await profileRepo.removeContact(contact.id);
        if (result.success) {
          await _loadProfile();
          if (mounted) {
            ScaffoldMessenger.of(context)
                .showSnackBar(const SnackBar(content: Text('Contact removed')));
          }
        } else {
          _showError(result.errorMessage ?? 'Failed to remove contact');
        }
      } finally {
        if (mounted) {
          setState(() => _isSaving = false);
        }
      }
    }
  }

  /// Start verification process for a contact
  Future<void> _startVerification(ContactInfo contact) async {
    setState(() => _isSaving = true);
    try {
      final profileRepo = ref.read(profileRepositoryProvider);
      final result = await profileRepo.startContactVerification(contact.id);

      if (result.success) {
        if (mounted) {
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(
              content: Text('Verification code sent to ${contact.value}'),
            ),
          );
          _showVerificationCodeDialog(contact);
        }
      } else {
        _showError(result.errorMessage ?? 'Failed to send verification code');
      }
    } finally {
      if (mounted) {
        setState(() => _isSaving = false);
      }
    }
  }

  /// Show dialog to enter verification code
  void _showVerificationCodeDialog(ContactInfo contact) {
    final codeController = TextEditingController();
    var isVerifying = false;

    showDialog(
      context: context,
      barrierDismissible: false,
      builder: (dialogContext) => StatefulBuilder(
        builder: (context, setDialogState) => AlertDialog(
          title: const Text('Enter Verification Code'),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                'A verification code has been sent to:',
                style: Theme.of(context).textTheme.bodyMedium,
              ),
              const SizedBox(height: 8),
              Text(
                contact.value,
                style: Theme.of(context).textTheme.bodyLarge
                    ?.copyWith(fontWeight: FontWeight.bold),
              ),
              const SizedBox(height: 16),
              TextField(
                controller: codeController,
                keyboardType: TextInputType.number,
                maxLength: 6,
                textAlign: TextAlign.center,
                style: const TextStyle(
                  fontSize: 24,
                  letterSpacing: 8,
                  fontWeight: FontWeight.bold,
                ),
                decoration: const InputDecoration(
                  labelText: 'Verification Code',
                  hintText: '000000',
                  counterText: '',
                  border: OutlineInputBorder(),
                ),
                autofocus: true,
                enabled: !isVerifying,
              ),
            ],
          ),
          actions: [
            TextButton(
              onPressed: isVerifying
                  ? null
                  : () => Navigator.pop(dialogContext),
              child: const Text('Cancel'),
            ),
            TextButton(
              onPressed: isVerifying
                  ? null
                  : () async {
                      final code = codeController.text.trim();
                      if (code.isEmpty || code.length != 6) {
                        return;
                      }

                      setDialogState(() => isVerifying = true);

                      final result = await _verifyContact(contact, code);

                      if (result) {
                        if (dialogContext.mounted) {
                          Navigator.pop(dialogContext);
                        }
                      } else {
                        setDialogState(() => isVerifying = false);
                      }
                    },
              child: isVerifying
                  ? const SizedBox(
                      width: 16,
                      height: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Text('Verify'),
            ),
          ],
        ),
      ),
    ).whenComplete(codeController.dispose);
  }

  /// Submit verification code
  Future<bool> _verifyContact(ContactInfo contact, String code) async {
    try {
      final profileRepo = ref.read(profileRepositoryProvider);
      final result = await profileRepo.verifyContact(contact.id, code);

      if (result.success) {
        await _loadProfile();
        if (mounted) {
          ScaffoldMessenger.of(context).showSnackBar(
            SnackBar(
              content: Text('${contact.value} verified successfully'),
              backgroundColor: AppTheme.brightGreen,
            ),
          );
        }
        return true;
      } else {
        _showError(result.errorMessage ?? 'Invalid verification code');
        return false;
      }
    } catch (e) {
      _showError('Verification failed: $e');
      return false;
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);

    return MyProfileEditScreen(
      onDone: context.navigateBack,
      onSaveExtras: _saveExtras,
      extraSections: [
        _buildSection(
          theme,
          title: 'About',
          child: TextField(
            controller: _bioController,
            decoration: const InputDecoration(
              hintText: 'Write something about yourself',
              prefixIcon: Icon(Icons.info_outline),
            ),
            maxLines: 3,
            maxLength: 200,
          ),
        ),
        _buildStatusSection(theme),
        _buildContactSection(
          theme,
          title: 'Email Addresses',
          icon: Icons.email_outlined,
          contacts: _contacts.where((c) => c.type == ContactType.email),
          onAdd: _showAddEmailDialog,
        ),
        _buildContactSection(
          theme,
          title: 'Phone Numbers',
          icon: Icons.phone_outlined,
          contacts: _contacts.where((c) => c.type == ContactType.phone),
          onAdd: _showAddPhoneDialog,
        ),
      ],
    );
  }

  Widget _buildSection(
    ThemeData theme, {
    required String title,
    required Widget child,
  }) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Text(
        title,
        style: theme.textTheme.labelLarge?.copyWith(
          fontWeight: FontWeight.w600,
          color: AppTheme.primaryGreen,
        ),
      ),
      const SizedBox(height: 8),
      child,
    ],
  );

  Widget _buildStatusSection(ThemeData theme) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Text(
        'Status',
        style: theme.textTheme.labelLarge?.copyWith(
          fontWeight: FontWeight.w600,
          color: AppTheme.primaryGreen,
        ),
      ),
      const SizedBox(height: 12),
      // Status selection chips
      Wrap(
        spacing: 8,
        runSpacing: 8,
        children: UserStatus.values.map((status) {
          final isSelected = _currentStatus == status;
          return ChoiceChip(
            label: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(
                  status.icon,
                  size: 16,
                  color: isSelected ? Colors.white : status.color,
                ),
                const SizedBox(width: 6),
                Text(status.label),
              ],
            ),
            selected: isSelected,
            onSelected: (selected) {
              if (selected) {
                setState(() => _currentStatus = status);
              }
            },
            selectedColor: status.color,
            labelStyle: TextStyle(
              color: isSelected ? Colors.white : theme.colorScheme.onSurface,
            ),
          );
        }).toList(),
      ),
      const SizedBox(height: 16),
      // Status description
      Text(
        _currentStatus.shortDescription,
        style: theme.textTheme.bodySmall?.copyWith(
          color: theme.colorScheme.onSurfaceVariant,
          fontStyle: FontStyle.italic,
        ),
      ),
      const SizedBox(height: 16),
      // Custom status message
      TextField(
        controller: _statusMessageController,
        decoration: InputDecoration(
          hintText: 'Set a custom status message',
          prefixIcon: const Icon(Icons.edit_note),
          suffixIcon: _statusMessageController.text.isNotEmpty
              ? IconButton(
                  icon: const Icon(Icons.clear),
                  onPressed: () {
                    setState(_statusMessageController.clear);
                  },
                )
              : null,
        ),
        maxLength: 100,
        onChanged: (_) => setState(() {}),
      ),
    ],
  );

  Widget _buildContactSection(
    ThemeData theme, {
    required String title,
    required IconData icon,
    required Iterable<ContactInfo> contacts,
    required VoidCallback onAdd,
  }) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Row(
        mainAxisAlignment: MainAxisAlignment.spaceBetween,
        children: [
          Text(
            title,
            style: theme.textTheme.labelLarge?.copyWith(
              fontWeight: FontWeight.w600,
              color: AppTheme.primaryGreen,
            ),
          ),
          IconButton(
            icon: const Icon(Icons.add_circle_outline),
            color: AppTheme.primaryGreen,
            onPressed: onAdd,
          ),
        ],
      ),
      const SizedBox(height: 8),
      if (contacts.isEmpty)
        Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(
            color: theme.colorScheme.surfaceContainerHighest,
            borderRadius: BorderRadius.circular(12),
          ),
          child: Row(
            children: [
              Icon(icon, color: theme.colorScheme.onSurfaceVariant),
              const SizedBox(width: 12),
              Text(
                'No ${title.toLowerCase()} added',
                style: theme.textTheme.bodyMedium?.copyWith(
                  color: theme.colorScheme.onSurfaceVariant,
                ),
              ),
            ],
          ),
        )
      else
        ...contacts.map((contact) => _buildContactTile(theme, contact)),
    ],
  );

  Widget _buildContactTile(ThemeData theme, ContactInfo contact) => Container(
    margin: const EdgeInsets.only(bottom: 8),
    decoration: BoxDecoration(
      color: theme.colorScheme.surface,
      borderRadius: BorderRadius.circular(12),
      boxShadow: [
        BoxShadow(
          color: Colors.black.withValues(alpha: 0.05),
          blurRadius: 10,
          offset: const Offset(0, 2),
        ),
      ],
    ),
    child: ListTile(
      leading: Icon(
        contact.type == ContactType.email
            ? Icons.email_outlined
            : Icons.phone_outlined,
        color: AppTheme.primaryGreen,
      ),
      title: Text(contact.value),
      subtitle: Row(
        children: [
          if (contact.isVerified)
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                const Icon(
                  Icons.verified,
                  size: 14,
                  color: AppTheme.brightGreen,
                ),
                const SizedBox(width: 4),
                Text(
                  'Verified',
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: AppTheme.brightGreen,
                  ),
                ),
              ],
            )
          else
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                const Icon(
                  Icons.warning_outlined,
                  size: 14,
                  color: Colors.orange,
                ),
                const SizedBox(width: 4),
                Text(
                  'Not verified',
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: Colors.orange,
                  ),
                ),
              ],
            ),
          if (contact.isPrimary) ...[
            const SizedBox(width: 8),
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: AppTheme.primaryGreen.withValues(alpha: 0.1),
                borderRadius: BorderRadius.circular(4),
              ),
              child: Text(
                'Primary',
                style: theme.textTheme.bodySmall?.copyWith(
                  color: AppTheme.primaryGreen,
                  fontWeight: FontWeight.w500,
                ),
              ),
            ),
          ],
        ],
      ),
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          // Verify button for unverified contacts
          if (!contact.isVerified)
            TextButton.icon(
              onPressed: _isSaving ? null : () => _startVerification(contact),
              icon: const Icon(Icons.verified_user_outlined, size: 16),
              label: const Text('Verify'),
              style: TextButton.styleFrom(
                foregroundColor: AppTheme.primaryGreen,
                padding: const EdgeInsets.symmetric(horizontal: 8),
              ),
            ),
          // Delete button
          IconButton(
            icon: const Icon(Icons.delete_outline),
            color: Colors.red.shade400,
            onPressed: _isSaving ? null : () => _removeContact(contact),
          ),
        ],
      ),
    ),
  );
}
