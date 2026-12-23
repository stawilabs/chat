import 'dart:async';
import 'dart:typed_data';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:connectrpc/protobuf.dart' as connect_protobuf;
import 'package:connectrpc/protocol/connect.dart' as connect_protocol;

/// Connect RPC `Transport` whose every call is authenticated by [AuthRuntime].
///
/// The runtime owns the access token and never surfaces it to callers; this
/// transport adapts the Connect protocol's `HttpClient` typedef onto the
/// runtime, so the generated service clients and Connect's own framing
/// (envelope, codec, errors) stay unchanged.
///
/// Each service client is pinned to its own base URL. Calls go out with the
/// absolute URL, which the runtime uses as is.
///
/// ## Streaming
///
/// Unary, client-streaming (uploads) and server-streaming (paged lists) calls
/// are one HTTP request and one response: the request is sent whole and the
/// reply is read whole. A bidirectional stream stays open both ways and runs
/// over a WebSocket; the public edge holds an HTTP request until its body
/// ends, so it could never start there. The gateway joins the socket's
/// messages back into the same Connect stream (`connectserver.Socket`).
class RuntimeTransport implements connect.Transport {
  RuntimeTransport({
    required AuthRuntime runtime,
    required Uri baseUrl,
    List<connect.Interceptor>? interceptors,
    Duration? timeout,
  }) : _runtime = runtime,
       _unary = _transport(
         baseUrl,
         interceptors,
         _buildHttpClient(runtime, baseUrl, timeout),
       ),
       _finite = _transport(
         baseUrl,
         interceptors,
         _buildHttpClient(runtime, baseUrl, timeout ?? _finiteStreamTimeout),
       ),
       _live = _transport(
         baseUrl,
         interceptors,
         _buildSocketClient(runtime, baseUrl),
       );

  /// An upload is one request, and a photo over a slow mobile link takes far
  /// longer than an ordinary call may.
  static const _finiteStreamTimeout = Duration(minutes: 10);

  /// Finds a dead connection, and keeps a quiet one from being dropped by the
  /// proxies on the way (Cloudflare closes one idle for about 100 seconds).
  static const _livePing = Duration(seconds: 25);

  final AuthRuntime _runtime;
  final connect.Transport _unary;
  final connect.Transport _finite;
  final connect.Transport _live;

  static connect.Transport _transport(
    Uri baseUrl,
    List<connect.Interceptor>? interceptors,
    connect.HttpClient httpClient,
  ) => connect_protocol.Transport(
    baseUrl: baseUrl.toString(),
    codec: const connect_protobuf.ProtoCodec(),
    httpClient: httpClient,
    interceptors: interceptors,
  );

  /// Exposed so consumers can verify the runtime they wired up. Kept
  /// internal to the package; not used by Connect itself.
  AuthRuntime get runtime => _runtime;

  @override
  Future<connect.UnaryResponse<I, O>> unary<I extends Object, O extends Object>(
    connect.Spec<I, O> spec,
    I input, [
    connect.CallOptions? options,
  ]) => _unary.unary(spec, input, options);

  @override
  Future<connect.StreamResponse<I, O>> stream<
    I extends Object,
    O extends Object
  >(connect.Spec<I, O> spec, Stream<I> input, [connect.CallOptions? options]) =>
      (spec.streamType == connect.StreamType.bidi ? _live : _finite).stream(
        spec,
        input,
        options,
      );

  /// Carries one bidirectional call over a WebSocket. Ending the request ends
  /// the call: a socket has no half-close.
  static connect.HttpClient _buildSocketClient(
    AuthRuntime runtime,
    Uri baseUrl,
  ) => (connect.HttpRequest req) async {
    final socket = await runtime.connect(
      _absoluteUrl(baseUrl, req.url),
      headers: {
        for (final h in req.header.entries)
          // The socket's reply carries no headers, so nothing could say that
          // a message was compressed.
          if (h.name.toLowerCase() != 'connect-accept-encoding')
            h.name: h.value,
      },
      pingInterval: _livePing,
    );

    final outgoing = (req.body ?? const Stream<Uint8List>.empty()).listen(
      socket.add,
      onError: (Object _) => unawaited(socket.close()),
      onDone: () => unawaited(socket.close()),
    );
    unawaited(
      req.signal?.future.then((_) => socket.close()) ?? Future<void>.value(),
    );

    Stream<Uint8List> incoming() async* {
      try {
        yield* socket.incoming;
      } finally {
        // Not awaited: the request is a generator waiting for the app's next
        // message, and cancelling it completes only when that arrives. The
        // app must hear that the stream ended now.
        unawaited(outgoing.cancel());
        unawaited(socket.close());
      }
    }

    return connect.HttpResponse(
      200,
      connect.Headers()..add('content-type', 'application/connect+proto'),
      incoming(),
      connect.Headers(),
    );
  };

  /// Adapter from Connect's [connect.HttpClient] typedef
  /// (`Future<HttpResponse> Function(HttpRequest)`) onto [AuthRuntime.send],
  /// which returns an error response whole, so Connect reads its code.
  ///
  /// Connect builds the request URL as `baseUrl + spec.procedure`. We pass
  /// the resulting absolute URL straight to the runtime; runtime v0.3.1+
  /// detects `http://` / `https://` prefixes and skips its own
  /// `apiBaseUrl` concatenation, preserving chat's per-service domains.
  /// Headers, body bytes, and the abort signal flow through verbatim. The
  /// runtime adds `Authorization` (and `DPoP` when bound) on top.
  static connect.HttpClient _buildHttpClient(
    AuthRuntime runtime,
    Uri baseUrl,
    Duration? timeout,
  ) {
    return (connect.HttpRequest req) async {
      final body = await _collectBody(req.body);
      final headersMap = <String, String>{};
      for (final h in req.header.entries) {
        headersMap[h.name] = h.value;
      }
      final absoluteUrl = _absoluteUrl(baseUrl, req.url);

      // Forward AbortSignal -> AuthError so the awaiting future surfaces the
      // cancellation rather than completing with a stale response.
      Future<ApiResponse> call() => runtime.send(
        absoluteUrl,
        method: req.method,
        headers: headersMap.isEmpty ? null : headersMap,
        body: body,
        timeout: timeout,
      );

      final ApiResponse res;
      final signal = req.signal;
      if (signal == null) {
        res = await call();
      } else {
        // Race the fetch against the signal; whoever resolves first wins.
        final completer = Completer<ApiResponse>();
        unawaited(
          signal.future.then((err) {
            if (!completer.isCompleted) completer.completeError(err);
          }),
        );
        unawaited(
          call().then(
            (value) {
              if (!completer.isCompleted) completer.complete(value);
            },
            onError: (Object err, StackTrace st) {
              if (!completer.isCompleted) completer.completeError(err, st);
            },
          ),
        );
        res = await completer.future;
      }

      final responseHeaders = connect.Headers();
      final unpacked = res.headers.keys.any(
        (name) => name.toLowerCase() == 'content-encoding',
      );
      res.headers.forEach((name, value) {
        final lower = name.toLowerCase();
        // The platform HTTP client has already unpacked the body but leaves
        // the headers, which Connect would refuse ("unsupported response
        // encoding") or unpack a second time.
        if (lower == 'content-encoding') return;
        // After unpacking, content-length still counts the compressed bytes,
        // and Connect rejects the reply ("promised N bytes, received M").
        if (unpacked && lower == 'content-length') return;
        responseHeaders.add(name, value);
      });

      return connect.HttpResponse(
        res.status,
        responseHeaders,
        Stream<Uint8List>.value(res.body),
        // HTTP/1 pipeline — trailers come over the wire as part of the
        // Connect framing in the body and are surfaced by the protocol
        // layer. The transport-level trailers stay empty.
        connect.Headers(),
      );
    };
  }

  /// Rebuilds the request URL as absolute so the runtime bypasses its
  /// own `apiBaseUrl` prepending.
  ///
  /// Connect already produces an absolute URL (`baseUrl + spec.procedure`)
  /// when it calls the httpClient, so in practice [reqUrl] is already
  /// absolute. We resolve against [baseUrl] defensively to tolerate
  /// path-only inputs.
  static String _absoluteUrl(Uri baseUrl, String reqUrl) {
    final parsed = Uri.parse(reqUrl);
    if (parsed.hasScheme) return parsed.toString();
    return baseUrl.resolveUri(parsed).toString();
  }

  static Future<Uint8List> _collectBody(Stream<Uint8List>? body) async {
    if (body == null) return Uint8List(0);
    final chunks = <Uint8List>[];
    var total = 0;
    await for (final chunk in body) {
      chunks.add(chunk);
      total += chunk.length;
    }
    if (chunks.length == 1) return chunks.first;
    final out = Uint8List(total);
    var offset = 0;
    for (final c in chunks) {
      out.setRange(offset, offset + c.length, c);
      offset += c.length;
    }
    return out;
  }
}
