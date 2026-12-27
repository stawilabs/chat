import 'package:material_ui/material_ui.dart';

/// Shown while the auth runtime restores the saved session on cold start.
///
/// Prevents a brief flash of the login screen before a stored session is
/// decrypted and loaded.
class AuthSplashScreen extends StatelessWidget {
  const AuthSplashScreen({super.key});

  @override
  Widget build(BuildContext context) {
    return const Scaffold(body: Center(child: CircularProgressIndicator()));
  }
}
