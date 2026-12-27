import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart'
    as runtime_auth;
import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart' show BuildContext;
import 'package:go_router/go_router.dart';
import 'package:riverpod_annotation/riverpod_annotation.dart';

import '../core/navigation/navigation_helper.dart';
import '../core/networking/api_config.dart';
import '../features/auth/data/auth_state_provider.dart';
import '../features/auth/ui/auth_splash_screen.dart';
import '../features/auth/ui/login_screen.dart';
import '../features/calls/ui/call_history_screen.dart';
import '../features/calls/ui/call_screen.dart';
import '../features/contacts/ui/contacts_screen.dart';
import '../features/messages/ui/chat_screen.dart';
import '../features/messages/ui/starred_messages_screen.dart';
import '../features/onboarding/data/onboarding_repository.dart';
import '../features/profile/ui/profile_edit_screen.dart';
import '../features/profile/ui/profile_screen.dart';
import '../features/profile/ui/profile_setup_screen.dart';
import '../features/rooms/ui/group_settings_screen.dart';
import '../features/rooms/ui/room_detail_screen.dart';
import '../features/rooms/ui/room_list_screen.dart';
import '../features/search/ui/global_search_screen.dart';
import '../features/settings/ui/account_settings_screen.dart';
import '../features/settings/ui/cache_settings_screen.dart';
import '../features/settings/ui/chat_settings_screen.dart';
import '../features/settings/ui/media_compression_settings_screen.dart';
import '../features/settings/ui/notification_settings_screen.dart';
import '../features/settings/ui/privacy_settings_screen.dart';
import '../features/settings/ui/security_settings_screen.dart';
import '../features/settings/ui/settings_screen.dart';
import '../features/settings/ui/storage_settings_screen.dart';
import '../features/settings/ui/theme_settings_screen.dart';
import '../features/stawi/ui/loan_detail_screen.dart';
import '../features/stawi/ui/my_money_screen.dart';
import '../features/stawi/ui/stawi_account_screen.dart';
import '../features/stawi/ui/stawi_room_screen.dart';

part 'router.g.dart';

/// Thin [ChangeNotifier] that re-triggers `GoRouter` redirects whenever
/// the runtime-sourced [authStateProvider] fires a new value.
///
/// Also caches onboarding completion so the synchronous `redirect`
/// callback can decide whether to send the user to `/profile/setup`
/// without touching secure storage on every navigation. A transient
/// [AuthState.loading] (initial restore, silent refresh, or an auth
/// infrastructure error) preserves the last known login status so the user
/// is never bounced to `/login` mid-refresh or while offline. Until the
/// runtime settles for the first time the app stays on the splash route.
class AuthRouterRefreshListenable extends ChangeNotifier {
  AuthRouterRefreshListenable(Ref ref) {
    // Seed synchronously from the runtime snapshot so the first redirect
    // pass distinguishes "still restoring the saved session" from a real
    // signed-out state.
    _applyRuntimeSnapshot(ref.read(runtime_auth.authRuntimeProvider).state);

    // Load initial onboarding state (async — redirect will re-evaluate
    // once the value lands and we call [notifyListeners]).
    final onboardingRepo = ref.read(onboardingRepositoryProvider);
    onboardingRepo.isProfileSetupComplete().then((complete) {
      if (_isProfileSetupComplete != complete) {
        _isProfileSetupComplete = complete;
        notifyListeners();
      }
    });

    // Re-run redirects whenever the runtime's auth state changes; also
    // re-check onboarding since its value depends on the logged-in user.
    ref.listen(authStateProvider, (previous, next) {
      next.when(
        data: (s) {
          switch (s) {
            case AuthState.authenticated:
              _isLoggedIn = true;
              _isSettled = true;
            case AuthState.unauthenticated:
              _isLoggedIn = false;
              _isSettled = true;
            case AuthState.loading:
              // Unsettled or transient: keep the last known login status.
              break;
          }
        },
        // Never treat provider loading/errors as a sign-out.
        loading: () {},
        error: (_, _) {},
      );
      onboardingRepo.isProfileSetupComplete().then((complete) {
        if (_isProfileSetupComplete != complete) {
          _isProfileSetupComplete = complete;
        }
        notifyListeners();
      });
      notifyListeners();
    });
  }

  void _applyRuntimeSnapshot(runtime_auth.AuthState state) {
    switch (state) {
      case runtime_auth.AuthState.authenticated:
      case runtime_auth.AuthState.refreshing:
        _isLoggedIn = true;
        _isSettled = true;
      case runtime_auth.AuthState.unauthenticated:
        _isLoggedIn = false;
        _isSettled = true;
      case runtime_auth.AuthState.initializing:
      case runtime_auth.AuthState.error:
        // Session restore has not produced a usable answer yet.
        _isLoggedIn = false;
        _isSettled = false;
    }
  }

  bool _isLoggedIn = false;
  bool _isSettled = false;
  bool _isProfileSetupComplete = false;

  /// Whether the runtime has resolved the initial session restore. While
  /// false the router shows the splash route instead of `/login`.
  bool get isSettled => _isSettled;

  /// Keeps the cached flag in step when setup is completed while its screen
  /// is open. Without this the next redirect still sees the old value and
  /// sends the user straight back to `/profile/setup`.
  void setProfileSetupComplete(bool complete) {
    if (_isProfileSetupComplete == complete) return;
    _isProfileSetupComplete = complete;
    notifyListeners();
  }

  /// Cached login status, updated reactively via [authStateProvider].
  bool get isLoggedIn => _isLoggedIn;

  /// Cached profile setup status, updated when auth state changes.
  bool get isProfileSetupComplete => _isProfileSetupComplete;
}

/// Sends a money route home when the build has money features off, so an old
/// link or notification never opens a screen without a backend.
@visibleForTesting
String? moneyRouteRedirect(BuildContext context, GoRouterState state) =>
    ApiConfig.moneyFeaturesEnabled ? null : '/';

/// Pure auth redirect decision used by the router.
///
/// While the session restore is unsettled the user waits on `/splash`, not
/// `/login`; once settled, only an explicit unauthenticated state signs the
/// user out.
@visibleForTesting
String? resolveAuthRedirect({
  required String location,
  required bool isSettled,
  required bool isLoggedIn,
  required bool isProfileSetupComplete,
}) {
  final isLoginRoute = location == '/login';
  final isSplashRoute = location == '/splash';
  final isSetupRoute = location == '/profile/setup';

  if (!isSettled) {
    return isSplashRoute ? null : '/splash';
  }
  if (!isLoggedIn && !isLoginRoute) {
    return '/login';
  }
  if (isLoggedIn && (isLoginRoute || isSplashRoute)) {
    return '/';
  }
  if (isLoggedIn && !isSetupRoute && !isLoginRoute) {
    if (!isProfileSetupComplete) {
      return '/profile/setup';
    }
  }
  return null;
}

/// Provider for the router refresh listenable.
@riverpod
AuthRouterRefreshListenable authRouterRefreshListenable(Ref ref) =>
    AuthRouterRefreshListenable(ref);

@riverpod
GoRouter router(Ref ref) {
  final refreshListenable = ref.watch(authRouterRefreshListenableProvider);

  return GoRouter(
    initialLocation: '/',
    refreshListenable: refreshListenable,
    redirect: (context, state) {
      // Auth decisions come from the refresh listener, which preserves the
      // last known session across transient `loading`/`refreshing` states
      // and never treats an auth infrastructure error as a sign-out.
      return resolveAuthRedirect(
        location: state.matchedLocation,
        isSettled: refreshListenable.isSettled,
        isLoggedIn: refreshListenable.isLoggedIn,
        isProfileSetupComplete: refreshListenable.isProfileSetupComplete,
      );
    },
    routes: [
      GoRoute(
        path: '/splash',
        builder: (context, state) => const AuthSplashScreen(),
      ),
      GoRoute(path: '/login', builder: (context, state) => const LoginScreen()),
      GoRoute(path: '/', builder: (context, state) => const RoomListScreen()),
      GoRoute(
        path: '/profile/setup',
        builder: (context, state) => const ProfileSetupScreen(),
      ),
      GoRoute(
        path: '/contacts/select',
        builder: (context, state) => const ContactsScreen(),
      ),
      GoRoute(
        path: '/settings',
        builder: (context, state) => const SettingsScreen(),
      ),
      GoRoute(
        path: '/settings/account',
        builder: (context, state) => const AccountSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/privacy',
        builder: (context, state) => const PrivacySettingsScreen(),
      ),
      GoRoute(
        path: '/settings/chats',
        builder: (context, state) => const ChatSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/notifications',
        builder: (context, state) => const NotificationSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/storage',
        builder: (context, state) => const StorageSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/security',
        builder: (context, state) => const SecuritySettingsScreen(),
      ),
      GoRoute(
        path: '/settings/storage/compression',
        builder: (context, state) => const MediaCompressionSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/storage/cache',
        builder: (context, state) => const CacheSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/theme',
        builder: (context, state) => const ThemeSettingsScreen(),
      ),
      GoRoute(
        path: '/settings/stawi',
        redirect: moneyRouteRedirect,
        builder: (context, state) => StawiAccountScreen(),
      ),
      GoRoute(
        path: '/money',
        redirect: moneyRouteRedirect,
        builder: (context, state) => MyMoneyScreen(),
      ),
      GoRoute(
        path: '/loan',
        redirect: moneyRouteRedirect,
        builder: (context, state) {
          final q = state.uri.queryParameters;
          final loanRef = NavigationHelper.loanRefFrom(q);
          if (loanRef == null) return const InvalidLoanLinkScreen();
          // The page names the other person from the loan itself; a link
          // carries no name.
          return LoanDetailScreen(ref: loanRef, roomId: q['room']);
        },
      ),
      GoRoute(
        path: '/chat/:roomId',
        builder: (context, state) {
          final roomId = state.pathParameters['roomId']!;
          final roomName = state.uri.queryParameters['name'] ?? 'Chat';
          return ChatScreen(roomId: roomId, roomName: roomName);
        },
      ),
      GoRoute(
        path: '/room/:roomId/details',
        builder: (context, state) {
          final roomId = state.pathParameters['roomId']!;
          final roomName = state.uri.queryParameters['name'] ?? 'Room Details';
          return RoomDetailScreen(roomId: roomId, roomName: roomName);
        },
      ),
      GoRoute(
        path: '/room/:roomId/stawi',
        redirect: moneyRouteRedirect,
        builder: (context, state) {
          final roomId = state.pathParameters['roomId']!;
          final roomName = state.uri.queryParameters['name'] ?? 'Room';
          return StawiRoomScreen(roomId: roomId, roomName: roomName);
        },
      ),
      GoRoute(
        path: '/room/:roomId/settings',
        builder: (context, state) {
          final roomId = state.pathParameters['roomId']!;
          final roomName =
              state.uri.queryParameters['name'] ?? 'Group Settings';
          return GroupSettingsScreen(roomId: roomId, roomName: roomName);
        },
      ),
      GoRoute(
        path: '/profile/edit',
        builder: (context, state) => const ProfileEditScreen(),
      ),
      GoRoute(
        path: '/profile/:profileId',
        builder: (context, state) {
          final profileId = state.pathParameters['profileId']!;
          return ProfileScreen(profileId: profileId);
        },
      ),
      GoRoute(
        path: '/messages/starred',
        builder: (context, state) => const StarredMessagesScreen(),
      ),
      GoRoute(
        path: '/call/:roomId',
        builder: (context, state) {
          final roomId = state.pathParameters['roomId']!;
          final roomName = state.uri.queryParameters['name'] ?? 'Call';
          return CallScreen(roomId: roomId, roomName: roomName);
        },
      ),
      GoRoute(
        path: '/calls/history',
        builder: (context, state) => const CallHistoryScreen(),
      ),
      GoRoute(
        path: '/search',
        builder: (context, state) => const GlobalSearchScreen(),
      ),
    ],
  );
}
