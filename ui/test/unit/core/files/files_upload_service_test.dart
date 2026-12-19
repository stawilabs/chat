import 'dart:typed_data';

import 'package:antinvestor_api_files/antinvestor_api_files.dart';
import 'package:connectrpc/test.dart';
import 'package:fixnum/fixnum.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/files/files_config_service.dart';
import 'package:stawi/core/files/files_upload_service.dart';
import 'package:stawi/core/files/files_url_utils.dart';

/// The largest part service-files accepts: it holds a part in memory and
/// refuses one over 1.5 MiB (`maxInMemoryFileBytes`).
const int _serverMaxPartBytes = 1536 * 1024;

/// Multipart uploads start above 100 MB.
const int _multipartThreshold = 100 * 1024 * 1024;

void main() {
  test('a multipart part is at most 1 MiB, under the files service cap', () {
    expect(multipartPartSize, lessThanOrEqualTo(1024 * 1024));
    expect(multipartPartSize, lessThan(_serverMaxPartBytes));
  });

  test(
    'a large upload goes up in contiguous parts the files service accepts',
    () async {
      final parts = <UploadMultipartPartRequest>[];
      CompleteMultipartUploadRequest? completed;

      final transport = FakeTransportBuilder()
          .unary(
            FilesService.getConfig,
            (_, _) => GetConfigResponse(maxUploadBytes: Int64(1 << 30)),
          )
          .unary(
            FilesService.createMultipartUpload,
            (_, _) => CreateMultipartUploadResponse(uploadId: 'up-1'),
          )
          .unary(FilesService.uploadMultipartPart, (req, _) {
            // Refuse what the server refuses, so an oversized part fails here
            // as it would against service-files.
            if (req.content.length > _serverMaxPartBytes) {
              throw StateError('part ${req.partNumber} is too large');
            }
            parts.add(req);
            return UploadMultipartPartResponse(
              etag: 'etag-${req.partNumber}',
              partNumber: req.partNumber,
              size: Int64(req.content.length),
            );
          })
          .unary(FilesService.completeMultipartUpload, (req, _) {
            completed = req;
            return CompleteMultipartUploadResponse(
              metadata: MediaMetadata(
                mediaId: 'media-1',
                contentUri: 'https://files.test/media-1',
              ),
            );
          })
          .build();
      final client = FilesServiceClient(transport);
      final service = FilesUploadService(
        () async => client,
        FilesConfigService(() async => client),
      );

      // Just over the multipart threshold, with a short final part.
      const size = _multipartThreshold + multipartPartSize + 12345;
      final bytes = Uint8List(size);
      for (var i = 0; i < size; i += 4096) {
        bytes[i] = i ~/ 4096 % 251;
      }
      final progress = <double>[];

      final result = await service.uploadBytes(
        bytes,
        'big.bin',
        'application/octet-stream',
        onProgress: progress.add,
      );

      expect(result.mediaId, 'media-1');
      expect(result.contentUri, 'https://files.test/media-1');

      const expectedParts = (size + multipartPartSize - 1) ~/ multipartPartSize;
      expect(parts, hasLength(expectedParts));
      var offset = 0;
      for (var i = 0; i < parts.length; i++) {
        final part = parts[i];
        expect(part.uploadId, 'up-1');
        expect(part.partNumber, i + 1);
        expect(part.content.length, lessThanOrEqualTo(multipartPartSize));
        expect(part.content.first, bytes[offset], reason: 'part ${i + 1}');
        offset += part.content.length;
      }
      expect(offset, size, reason: 'the parts carry every byte once');
      expect(parts.last.content.length, 12345);

      expect(completed?.uploadId, 'up-1');
      expect(completed?.parts.map((p) => p.partNumber), [
        for (var n = 1; n <= expectedParts; n++) n,
      ]);
      expect(completed?.parts.map((p) => p.etag), [
        for (var n = 1; n <= expectedParts; n++) 'etag-$n',
      ]);
      expect(progress.last, 1.0);
    },
  );

  test(
    'a public image is uploaded as public and opens without a sign-in',
    () async {
      final sent = <UploadContentRequest>[];
      final transport = FakeTransportBuilder()
          .unary(
            FilesService.getConfig,
            (_, _) => GetConfigResponse(maxUploadBytes: Int64(1 << 30)),
          )
          .client(FilesService.uploadContent, (requests, _) async {
            sent.addAll(await requests.toList());
            return UploadContentResponse(
              mediaId: 'media-1',
              contentUri: 'mxc://files.test/media-1',
            );
          })
          .build();
      final client = FilesServiceClient(transport);
      final service = FilesUploadService(
        () async => client,
        FilesConfigService(() async => client),
        withoutMetadata: (image) async => Uint8List.sublistView(image, 0, 2),
      );

      final result = await service.uploadPublicImage(
        Uint8List.fromList([1, 2, 3]),
        'profile_photo.jpg',
      );

      expect(
        sent.first.metadata.visibility,
        MediaMetadata_Visibility.VISIBILITY_PUBLIC,
      );
      expect(sent.skip(1).expand((r) => r.chunk), [
        1,
        2,
      ], reason: 'the photo goes up without its metadata');
      expect(
        result.contentUri,
        'https://api.stawi.org/files/v1/public/media/api.stawi.org/media-1',
      );

      await service.uploadBytes(Uint8List(3), 'note.txt', 'text/plain');
      expect(
        sent[2].metadata.hasVisibility(),
        isFalse,
        reason: 'other uploads stay private',
      );
    },
  );

  test('only our own public files count as profile photos', () {
    const base = 'https://api.stawi.org/files';
    expect(publicMediaId(base, publicContentUrl(base, 'media-1')), 'media-1');
    for (final url in [
      null,
      '',
      'mxc://api.stawi.org/media-1',
      'https://example.com/v1/public/media/api.stawi.org/media-1',
      'https://api.stawi.org.example.com/files/v1/public/media/api.stawi.org/x',
      '${publicContentUrl(base, '')}../../../../other',
    ]) {
      expect(publicMediaId(base, url), isNull, reason: '$url');
    }
  });
}
