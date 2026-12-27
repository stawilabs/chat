import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/app/router.dart';
import 'package:stawi/features/onboarding/data/onboarding_repository.dart';

import '../../../support/mock_auth_runtime.dart';

class _FakeOnboardingRepository extends OnboardingRepository {
  _FakeOnboardingRepository({this.complete = true})
    : super(const FlutterSecureStorage());

  final bool complete;

  @override
  Future<bool> isProfileSetupComplete() async => complete;
}

Future<void> _flush() async {
  await Future<void>.delayed(Duration.zero);
  await Future<void>.delayed(Duration.zero);
}

ProviderContainer _container(MockAuthRuntime runtime, {bool setup = true}) {
  final container = ProviderContainer(
    overrides: [
      authRuntimeProvider.overrideWithValue(runtime),
      onboardingRepositoryProvider.overrideWithValue(
        _FakeOnboardingRepository(complete: setup),
      ),
    ],
  );
  addTearDown(container.dispose);
  addTearDown(runtime.dispose);
  return container;
}

void main() {
  group('resolveAuthRedirect', () {
    test('waits on splash while session restore is unsettled', () {
      expect(
        resolveAuthRedirect(
          location: '/',
          isSettled: false,
          isLoggedIn: false,
          isProfileSetupComplete: true,
        ),
        '/splash',
      );
      expect(
        resolveAuthRedirect(
          location: '/splash',
          isSettled: false,
          isLoggedIn: false,
          isProfileSetupComplete: true,
        ),
        isNull,
      );
    });

    test('signed-out settled user goes to login', () {
      expect(
        resolveAuthRedirect(
          location: '/splash',
          isSettled: true,
          isLoggedIn: false,
          isProfileSetupComplete: true,
        ),
        '/login',
      );
    });

    test('signed-in user leaves login and splash for home', () {
      expect(
        resolveAuthRedirect(
          location: '/login',
          isSettled: true,
          isLoggedIn: true,
          isProfileSetupComplete: true,
        ),
        '/',
      );
      expect(
        resolveAuthRedirect(
          location: '/splash',
          isSettled: true,
          isLoggedIn: true,
          isProfileSetupComplete: true,
        ),
        '/',
      );
    });

    test('signed-in user missing profile setup is routed to setup', () {
      expect(
        resolveAuthRedirect(
          location: '/',
          isSettled: true,
          isLoggedIn: true,
          isProfileSetupComplete: false,
        ),
        '/profile/setup',
      );
    });
  });

  group('AuthRouterRefreshListenable', () {
    test('does not treat startup initializing/error as signed out', () async {
      final runtime = MockAuthRuntime(initialState: AuthState.initializing);
      final container = _container(runtime);
      final sub = container.listen(
        authRouterRefreshListenableProvider,
        (_, _) {},
      );
      addTearDown(sub.close);
      final listenable = container.read(authRouterRefreshListenableProvider);
      addTearDown(listenable.dispose);

      expect(listenable.isSettled, isFalse);
      expect(listenable.isLoggedIn, isFalse);

      runtime.setAuthState(AuthState.error);
      await _flush();
      expect(listenable.isSettled, isFalse);
      expect(listenable.isLoggedIn, isFalse);
    });

    test('keeps login through refreshing and transient error', () async {
      final runtime = MockAuthRuntime(initialState: AuthState.initializing);
      final container = _container(runtime);
      final sub = container.listen(
        authRouterRefreshListenableProvider,
        (_, _) {},
      );
      addTearDown(sub.close);
      final listenable = container.read(authRouterRefreshListenableProvider);
      addTearDown(listenable.dispose);
      await _flush();

      runtime.setAuthState(AuthState.authenticated);
      await _flush();
      expect(listenable.isSettled, isTrue);
      expect(listenable.isLoggedIn, isTrue);

      runtime.setAuthState(AuthState.refreshing);
      await _flush();
      expect(listenable.isLoggedIn, isTrue);

      runtime.setAuthState(AuthState.error);
      await _flush();
      expect(listenable.isLoggedIn, isTrue);

      runtime.setAuthState(AuthState.unauthenticated);
      await _flush();
      expect(listenable.isSettled, isTrue);
      expect(listenable.isLoggedIn, isFalse);
    });
  });
}
