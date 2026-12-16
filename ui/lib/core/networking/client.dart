/// API Client providers and transport configuration
///
/// This module provides Riverpod providers for all API clients used
/// in the application, including authentication, token management,
/// and service-specific clients.
library;

import 'package:antinvestor_api_common/antinvestor_api_common.dart';
import 'package:antinvestor_api_device/antinvestor_api_device.dart';
import 'package:antinvestor_api_files/antinvestor_api_files.dart'
    hide
        Struct,
        Value,
        ListValue,
        NullValue,
        Timestamp,
        ContactLink,
        PageCursor;
import 'package:antinvestor_api_profile/antinvestor_api_profile.dart'
    hide Struct, Value, ListValue, NullValue, Timestamp;
import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart'
    hide
        Struct,
        Value,
        ListValue,
        NullValue,
        Timestamp,
        ContactLink,
        PageCursor;

import 'api_config.dart';
import 'runtime_transport.dart';

// ============================================================================
// Client type aliases and factory functions
//
// These were previously exported by stawi_api_chat and
// antinvestor_api_files (removed in v1.54.0) and by antinvestor_api_device
// (removed in 2.0.0).
// ============================================================================

/// Type alias for Chat client for convenience.
typedef ChatClient = ConnectClientBase<ChatServiceClient>;

/// Type alias for Gateway client for convenience.
typedef GatewayClient = ConnectClientBase<GatewayServiceClient>;

/// Type alias for Files client for convenience.
typedef FilesClient = ConnectClientBase<FilesServiceClient>;

/// Type alias for Device client for convenience.
typedef DeviceClient = ConnectClientBase<DeviceServiceClient>;

/// Creates a new Chat service client. Auth is handled by the transport
/// (RuntimeTransport routes through AuthRuntime.fetch); SDK auth interceptors
/// are not wired.
Future<ChatClient> newChatClient({
  required TransportFactory createTransport,
  String? endpoint,
}) {
  return newClient<ChatServiceClient>(
    defaultEndpoint: endpoint ?? ApiConfig.chatBaseUrl,
    createServiceClient: ChatServiceClient.new,
    createTransport: createTransport,
    endpoint: endpoint,
  );
}

/// Creates a new Gateway service client.
Future<GatewayClient> newGatewayClient({
  required TransportFactory createTransport,
  String? endpoint,
}) {
  return newClient<GatewayServiceClient>(
    defaultEndpoint: endpoint ?? ApiConfig.gatewayBaseUrl,
    createServiceClient: GatewayServiceClient.new,
    createTransport: createTransport,
    endpoint: endpoint,
  );
}

/// Creates a new Files service client.
Future<FilesClient> newFilesClient({
  required TransportFactory createTransport,
  String? endpoint,
}) {
  return newClient<FilesServiceClient>(
    defaultEndpoint: endpoint ?? ApiConfig.filesBaseUrl,
    createServiceClient: FilesServiceClient.new,
    createTransport: createTransport,
    endpoint: endpoint,
  );
}

/// Creates a new Device service client.
Future<DeviceClient> newDeviceClient({
  required TransportFactory createTransport,
  String? endpoint,
}) {
  return newClient<DeviceServiceClient>(
    defaultEndpoint: endpoint ?? ApiConfig.devicesBaseUrl,
    createServiceClient: DeviceServiceClient.new,
    createTransport: createTransport,
    endpoint: endpoint,
  );
}

/// Secure storage provider for token access
final secureStorageProvider = Provider<FlutterSecureStorage>(
  (ref) => const FlutterSecureStorage(),
);

typedef CreateTransportFn = connect.Transport Function(
  Uri baseUrl,
  List<connect.Interceptor> interceptors,
);

/// Builds a [TransportFactory] that routes every Connect RPC through
/// `AuthRuntime.fetch` via `RuntimeTransport`.
CreateTransportFn createRuntimeTransportFactory(AuthRuntime runtime) {
  return (Uri baseUrl, List<connect.Interceptor> interceptors) {
    return RuntimeTransport(
      runtime: runtime,
      baseUrl: baseUrl,
      interceptors: interceptors,
    );
  };
}

// ============================================================================
// Service Client Providers
// ============================================================================

/// Chat client provider - Connect transport routes through `AuthRuntime.fetch`
/// via `RuntimeTransport`.
final chatClientProvider = FutureProvider<ChatClient>((ref) async {
  final runtime = ref.watch(authRuntimeProvider);

  return newChatClient(
    createTransport: createRuntimeTransportFactory(runtime),
    endpoint: ApiConfig.chatBaseUrl,
  );
});

/// Gateway client provider - Connect transport routes through runtime.fetch.
final gatewayClientProvider = FutureProvider<GatewayClient>((ref) async {
  final runtime = ref.watch(authRuntimeProvider);

  return newGatewayClient(
    createTransport: createRuntimeTransportFactory(runtime),
    endpoint: ApiConfig.gatewayBaseUrl,
  );
});

/// Device client provider - Connect transport routes through runtime.fetch.
final deviceClientProvider = FutureProvider<DeviceClient>((ref) async {
  final runtime = ref.watch(authRuntimeProvider);

  return newDeviceClient(
    createTransport: createRuntimeTransportFactory(runtime),
    endpoint: ApiConfig.devicesBaseUrl,
  );
});

/// Profile client provider - Connect transport routes through runtime.fetch.
final profileClientProvider = FutureProvider<ProfileClient>((ref) async {
  final runtime = ref.watch(authRuntimeProvider);

  return newProfileClient(
    createTransport: createRuntimeTransportFactory(runtime),
    endpoint: ApiConfig.profileBaseUrl,
  );
});

/// Files client provider - Connect transport routes through runtime.fetch.
final filesClientProvider = FutureProvider<FilesClient>((ref) async {
  final runtime = ref.watch(authRuntimeProvider);

  return newFilesClient(
    createTransport: createRuntimeTransportFactory(runtime),
    endpoint: ApiConfig.filesBaseUrl,
  );
});

/// Legacy providers for backward compatibility - expose the underlying service clients
final chatServiceClientProvider = FutureProvider<ChatServiceClient>((
  ref,
) async {
  final client = await ref.watch(chatClientProvider.future);
  return client.stub;
});

final gatewayServiceClientProvider = FutureProvider<GatewayServiceClient>((
  ref,
) async {
  final client = await ref.watch(gatewayClientProvider.future);
  return client.stub;
});

final deviceServiceClientProvider = FutureProvider<DeviceServiceClient>((
  ref,
) async {
  final client = await ref.watch(deviceClientProvider.future);
  return client.stub;
});

final profileServiceClientProvider = FutureProvider<ProfileServiceClient>((
  ref,
) async {
  final client = await ref.watch(profileClientProvider.future);
  return client.stub;
});

final filesServiceClientProvider = FutureProvider<FilesServiceClient>((
  ref,
) async {
  final client = await ref.watch(filesClientProvider.future);
  return client.stub;
});
