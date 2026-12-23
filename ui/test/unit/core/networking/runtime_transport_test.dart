import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/networking/runtime_transport.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

import '../../../support/mock_auth_runtime.dart';

/// A socket whose far end the test plays.
class _Socket implements AuthenticatedSocket {
  final fromServer = StreamController<Uint8List>();
  final toServer = <List<int>>[];
  int closes = 0;

  @override
  Stream<Uint8List> get incoming => fromServer.stream;

  @override
  void add(List<int> message) => toServer.add(message);

  @override
  int? get closeCode => null;

  @override
  Future<void> close([int? code, String? reason]) async {
    closes++;
    if (!fromServer.isClosed) unawaited(fromServer.close());
  }
}

Uint8List _frame(List<int> message, {int flags = 0}) => Uint8List.fromList([
  flags,
  ...(ByteData(4)..setUint32(0, message.length)).buffer.asUint8List(),
  ...message,
]);

ApiResponse _reply(int status, List<int> body, String type) => ApiResponse(
  status: status,
  headers: {'content-type': type},
  body: Uint8List.fromList(body),
);

void main() {
  final base = Uri.parse('https://gateway.example.com');

  test('a live stream carries both directions while it is open', () async {
    final socket = _Socket();
    late String dialled;
    final runtime = MockAuthRuntime.authenticated()
      ..connectHandler = (path) async {
        dialled = path;
        return socket;
      };
    final client = pb.GatewayServiceClient(
      RuntimeTransport(runtime: runtime, baseUrl: base),
    );

    final requests = StreamController<pb.StreamRequest>()
      ..add(pb.StreamRequest(hello: pb.StreamHello(resumeToken: 'r1')));
    var opened = false;
    final replies = StreamIterator(
      client.stream(requests.stream, onHeader: (_) => opened = true),
    );

    final first = replies.moveNext();
    await pumpEventQueue();
    expect(opened, isTrue);
    expect(
      dialled,
      'https://gateway.example.com/chat.v1.GatewayService/Stream',
    );

    socket.fromServer.add(_frame(pb.StreamResponse(id: 'one').writeToBuffer()));
    expect(await first, isTrue);
    expect(replies.current.id, 'one');

    // Still open: the client speaks again after hearing an answer.
    final sent = socket.toServer.length;
    requests.add(pb.StreamRequest());
    await pumpEventQueue();
    expect(socket.toServer.length, greaterThan(sent));
    socket.fromServer.add(_frame(pb.StreamResponse(id: 'two').writeToBuffer()));
    expect(await replies.moveNext(), isTrue);
    expect(replies.current.id, 'two');

    await requests.close();
    await pumpEventQueue();
    expect(socket.closes, greaterThan(0));
    await replies.cancel();
  });

  test("a live stream ends with the gateway's own error", () async {
    final socket = _Socket();
    final client = pb.GatewayServiceClient(
      RuntimeTransport(
        runtime: MockAuthRuntime.authenticated()
          ..connectHandler = (_) async => socket,
        baseUrl: base,
      ),
    );
    final replies = client.stream(StreamController<pb.StreamRequest>().stream);
    socket.fromServer.add(
      _frame(
        utf8.encode('{"error":{"code":"resource_exhausted","message":"busy"}}'),
        flags: 2,
      ),
    );
    // The gateway closes the socket after its last message. The app's side of
    // the request is still open, as it always is in use.
    unawaited(socket.fromServer.close());
    await expectLater(
      replies.toList(),
      throwsA(
        isA<connect.ConnectException>()
            .having((e) => e.code, 'code', connect.Code.resourceExhausted)
            .having((e) => e.message, 'message', 'busy'),
      ),
    );
  });

  test('a refused socket never reports the stream open', () async {
    final client = pb.GatewayServiceClient(
      RuntimeTransport(
        runtime: MockAuthRuntime.authenticated()
          ..connectHandler = (_) async =>
              throw AuthError(AuthErrorCode.apiUnauthorized, 'refused: 401'),
        baseUrl: base,
      ),
    );
    var opened = false;
    await expectLater(
      client
          .stream(
            Stream.value(pb.StreamRequest()),
            onHeader: (_) => opened = true,
          )
          .toList(),
      throwsA(anything),
    );
    expect(opened, isFalse);
  });

  test('a server stream reads every page of one reply', () async {
    final runtime = MockAuthRuntime.authenticated(
      fetchHandler:
          (
            path, {
            String? method,
            Map<String, String>? headers,
            Object? body,
            Duration? timeout,
          }) async => _reply(200, [
            ..._frame(
              pb.SearchRoomsResponse(data: [pb.Room(id: 'a')]).writeToBuffer(),
            ),
            ..._frame(
              pb.SearchRoomsResponse(data: [pb.Room(id: 'b')]).writeToBuffer(),
            ),
            ..._frame(utf8.encode('{}'), flags: 2),
          ], 'application/connect+proto'),
    );
    final client = pb.ChatServiceClient(
      RuntimeTransport(runtime: runtime, baseUrl: base),
    );
    final pages = await client.searchRooms(pb.SearchRoomsRequest()).toList();
    expect([for (final p in pages) p.data.single.id], ['a', 'b']);
  });

  test('a refused call keeps its Connect code', () async {
    final client = pb.ChatServiceClient(
      RuntimeTransport(
        runtime: MockAuthRuntime.authenticated(
          fetchHandler:
              (
                path, {
                String? method,
                Map<String, String>? headers,
                Object? body,
                Duration? timeout,
              }) async => _reply(
                403,
                utf8.encode(
                  '{"code":"permission_denied","message":"not a member"}',
                ),
                'application/json',
              ),
        ),
        baseUrl: base,
      ),
    );
    await expectLater(
      client.getEvent(pb.GetEventRequest()),
      throwsA(
        isA<connect.ConnectException>()
            .having((e) => e.code, 'code', connect.Code.permissionDenied)
            .having((e) => e.message, 'message', 'not a member'),
      ),
    );
  });

  test('unpacked replies drop stale content-encoding and length', () async {
    final client = pb.ChatServiceClient(
      RuntimeTransport(
        runtime: MockAuthRuntime.authenticated(
          fetchHandler:
              (
                path, {
                String? method,
                Map<String, String>? headers,
                Object? body,
                Duration? timeout,
              }) async => ApiResponse(
                status: 200,
                // The platform HTTP client decompresses the body but leaves
                // these headers: Connect then refuses the plain bytes
                // ('unsupported response encoding "gzip"') or rejects the
                // length ('promised 410 bytes, received ...').
                headers: {
                  'content-type': 'application/proto',
                  'content-encoding': 'gzip',
                  'content-length': '410',
                },
                body: Uint8List.fromList(pb.GetEventResponse().writeToBuffer()),
              ),
        ),
        baseUrl: base,
      ),
    );

    final response = await client.getEvent(pb.GetEventRequest());
    expect(response, isA<pb.GetEventResponse>());
  });
}
