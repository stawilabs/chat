import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart'
    as runtime_auth;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/features/auth/data/auth_state_provider.dart';

import '../../../support/mock_auth_runtime.dart';

Future<void> _flush() => Future<void>.delayed(Duration.zero);

ProviderContainer _container(MockAuthRuntime runtime) {
  final container = ProviderContainer(
    overrides: [runtime_auth.authRuntimeProvider.overrideWithValue(runtime)],
  );
  addTearDown(container.dispose);
  addTearDown(runtime.dispose);
  return container;
}

void main() {
  test('initializing exposes loading until the runtime settles', () async {
    final runtime = MockAuthRuntime(
      initialState: runtime_auth.AuthState.initializing,
    );
    final container = _container(runtime);

    final sub = container.listen(authStateProvider, (_, _) {});
    addTearDown(sub.close);
    expect(await container.read(authStateProvider.future), AuthState.loading);

    runtime.setAuthState(runtime_auth.AuthState.unauthenticated);
    await _flush();
    expect(container.read(authStateProvider).value, AuthState.unauthenticated);
  });

  test('cold-start runtime error is loading, never unauthenticated', () async {
    final runtime = MockAuthRuntime(
      initialState: runtime_auth.AuthState.initializing,
    );
    final container = _container(runtime);

    final sub = container.listen(authStateProvider, (_, _) {});
    addTearDown(sub.close);
    await container.read(authStateProvider.future);

    runtime.setAuthState(runtime_auth.AuthState.error);
    await _flush();
    expect(container.read(authStateProvider).value, AuthState.loading);
  });

  test('authentication is preserved through refreshing and error', () async {
    final runtime = MockAuthRuntime(
      initialState: runtime_auth.AuthState.initializing,
    );
    final container = _container(runtime);

    final sub = container.listen(authStateProvider, (_, _) {});
    addTearDown(sub.close);
    await container.read(authStateProvider.future);

    runtime.setAuthState(runtime_auth.AuthState.authenticated);
    await _flush();
    expect(container.read(authStateProvider).value, AuthState.authenticated);

    runtime.setAuthState(runtime_auth.AuthState.refreshing);
    await _flush();
    expect(
      container.read(authStateProvider).value,
      AuthState.authenticated,
      reason: 'a background token refresh keeps the session active',
    );

    runtime.setAuthState(runtime_auth.AuthState.error);
    await _flush();
    expect(
      container.read(authStateProvider).value,
      AuthState.authenticated,
      reason: 'an infrastructure error must not flip to unauthenticated',
    );

    runtime.setAuthState(runtime_auth.AuthState.unauthenticated);
    await _flush();
    expect(container.read(authStateProvider).value, AuthState.unauthenticated);
  });
}
