import 'dart:convert';
import 'dart:typed_data';

import 'package:antinvestor_api_files/antinvestor_api_files.dart';
import 'package:antinvestor_auth_runtime/antinvestor_auth_runtime.dart';
import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/networking/runtime_transport.dart';

import '../../../support/mock_auth_runtime.dart';

/// Envelopes a Connect message: 1 flag byte, 4-byte big-endian length, data.
Uint8List _envelope(int flags, List<int> data) {
  final out = Uint8List(5 + data.length);
  out[0] = flags;
  ByteData.sublistView(out).setUint32(1, data.length);
  out.setAll(5, data);
  return out;
}

/// Splits a Connect request body back into message payloads (flag 0 only).
List<List<int>> _splitEnvelopes(Uint8List bytes) {
  final messages = <List<int>>[];
  final view = ByteData.sublistView(bytes);
  var offset = 0;
  while (offset < bytes.length) {
    final flags = bytes[offset];
    final length = view.getUint32(offset + 1);
    final payload = bytes.sublist(offset + 5, offset + 5 + length);
    if (flags == 0) messages.add(payload);
    offset += 5 + length;
  }
  return messages;
}

void main() {
  const procedure = '/files.v1.FilesService/UploadContent';
  const spec = connect.Spec(
    procedure,
    connect.StreamType.client,
    UploadContentRequest.new,
    UploadContentResponse.new,
  );

  group('RuntimeTransport', () {
    test('carries client-streaming RPCs through unary runtime.fetch', () async {
      Uint8List? capturedBody;
      String? capturedContentType;

      final runtime = MockAuthRuntime.authenticated(
        fetchHandler: (path, {method = 'GET', headers, body, timeout}) async {
          capturedBody = body! as Uint8List;
          capturedContentType = headers?['content-type'];

          final response = UploadContentResponse(
            contentUri:
                'https://files.example/v1/media/download/files.example/media-1',
            mediaId: 'media-1',
            serverName: 'files.example',
          );

          return ApiResponse(
            status: 200,
            headers: const {'content-type': 'application/connect+proto'},
            body: Uint8List.fromList([
              ..._envelope(0, response.writeToBuffer()),
              ..._envelope(2, utf8.encode('{}')),
            ]),
          );
        },
      );

      final transport = RuntimeTransport(
        runtime: runtime,
        baseUrl: Uri.parse('https://files.example'),
      );

      final input = Stream.fromIterable([
        UploadContentRequest(
          metadata: UploadMetadata(
            contentType: 'image/jpeg',
            filename: 'profile_photo.jpg',
          ),
        ),
        UploadContentRequest(chunk: Uint8List.fromList([1, 2, 3])),
      ]);

      final response = await connect.Client(transport).client(spec, input);

      expect(response.mediaId, 'media-1');
      expect(runtime.fetchCalls, ['https://files.example$procedure']);
      expect(capturedContentType, startsWith('application/connect+proto'));

      final sent = _splitEnvelopes(capturedBody!);
      expect(sent, hasLength(2));
      expect(
        UploadContentRequest.fromBuffer(sent[0]).metadata.filename,
        'profile_photo.jpg',
      );
      expect(UploadContentRequest.fromBuffer(sent[1]).chunk, [1, 2, 3]);
    });

    test('still rejects server-streaming RPCs', () async {
      final runtime = MockAuthRuntime.authenticated();
      final transport = RuntimeTransport(
        runtime: runtime,
        baseUrl: Uri.parse('https://chat.example'),
      );

      const serverSpec = connect.Spec(
        '/chat.v1.ChatService/Connect',
        connect.StreamType.server,
        UploadContentRequest.new,
        UploadContentResponse.new,
      );

      final stream = connect.Client(transport)
          .server(serverSpec, UploadContentRequest());

      await expectLater(stream, emitsError(isA<UnimplementedError>()));
    });
  });
}
