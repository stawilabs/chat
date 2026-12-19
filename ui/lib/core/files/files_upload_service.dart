import 'dart:async';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'package:antinvestor_api_files/antinvestor_api_files.dart';
import 'package:fixnum/fixnum.dart';
import 'package:flutter/foundation.dart' show kIsWeb, visibleForTesting;
import 'package:flutter_image_compress/flutter_image_compress.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../logging/app_logger.dart';
import '../networking/client.dart';
import 'files_config_service.dart';
import 'files_url_utils.dart';

/// Default chunk size for streaming uploads (256KB).
const int _uploadChunkSize = 256 * 1024;

/// Threshold for using multipart upload (100MB).
const int _multipartThreshold = 100 * 1024 * 1024;

/// Part size for multipart uploads (1 MiB).
///
/// The files service holds a part in memory and refuses one over 1.5 MiB
/// (its read limit is 1.75 MiB per message), so a part must stay under
/// that; 1 MiB leaves room for the request envelope.
@visibleForTesting
const int multipartPartSize = 1024 * 1024;

/// Result of an upload operation using direct HTTP URLs.
class FilesUploadResult {
  const FilesUploadResult({
    required this.contentUri,
    required this.mediaId,
    required this.serverName,
  });

  /// The direct HTTP URL for the content.
  final String contentUri;

  /// The media ID component.
  final String mediaId;

  /// The server name component.
  final String serverName;

  /// Legacy-compatible file URL getter.
  ///
  /// Returns the HTTP URL for backward compatibility with code
  /// that expects a `fileUrl` field.
  String get fileUrl => contentUri;
}

/// Service for uploading files via the proto [FilesServiceClient.uploadContent]
/// streaming RPC.
///
/// Provides a unified streaming upload path that works for all file sizes.
class FilesUploadService {
  FilesUploadService(
    this._getClient,
    this._configService, {
    @visibleForTesting this.withoutMetadata = _withoutMetadata,
  });

  final Future<Uint8List> Function(Uint8List image) withoutMetadata;

  final Future<FilesServiceClient> Function() _getClient;
  final FilesConfigService _configService;

  String get _baseUrl => _configService.baseUrl;

  /// Upload a [File] via streaming RPC.
  ///
  /// Reads the file in chunks to avoid loading it entirely into memory.
  /// Calls [onProgress] with values from 0.0 to 1.0 during upload.
  ///
  /// Throws [StateError] if the file exceeds the server's max upload size.
  Future<FilesUploadResult> uploadFile(
    File file, {
    String? mimeType,
    void Function(double progress)? onProgress,
  }) async {
    final fileSize = await file.length();
    final fileName = file.path.split('/').last;
    final detectedMime = mimeType ?? _detectMimeType(fileName);

    await _validateFileSize(fileSize);

    final client = await _getClient();

    // Produced as the call reads it: filling a queue first would wait for a
    // reader that only arrives afterwards.
    Stream<UploadContentRequest> requests() async* {
      yield UploadContentRequest(
        metadata: UploadMetadata(
          contentType: detectedMime,
          filename: fileName,
          totalSize: Int64(fileSize),
        ),
      );
      final randomAccess = await file.open();
      try {
        var bytesSent = 0;
        while (bytesSent < fileSize) {
          final chunk = await randomAccess.read(_uploadChunkSize);
          if (chunk.isEmpty) break;
          yield UploadContentRequest(chunk: chunk);
          bytesSent += chunk.length;
          onProgress?.call(bytesSent / fileSize);
        }
      } finally {
        await randomAccess.close();
      }
    }

    final response = await client.uploadContent(requests());
    final uploadUrl = contentUrlFromResponse(_baseUrl, response);

    AppLogger.info(
      'File uploaded via HTTP',
      data: {'contentUrl': uploadUrl, 'fileName': fileName, 'size': fileSize},
    );

    return FilesUploadResult(
      contentUri: uploadUrl,
      mediaId: response.mediaId,
      serverName: response.serverName,
    );
  }

  /// Upload a picture anyone may see, such as a profile photo.
  ///
  /// It is sent as a JPEG without metadata: a photo can carry the place it
  /// was taken. The returned URL opens without a sign-in, so image widgets
  /// can load it.
  Future<FilesUploadResult> uploadPublicImage(
    Uint8List bytes,
    String filename,
  ) async {
    final image = await withoutMetadata(bytes);
    await _validateFileSize(image.length);
    final result = await _uploadBytesStreaming(
      image,
      filename,
      'image/jpeg',
      null,
      visibility: MediaMetadata_Visibility.VISIBILITY_PUBLIC,
    );
    return FilesUploadResult(
      contentUri: publicContentUrl(_baseUrl, result.mediaId),
      mediaId: result.mediaId,
      serverName: result.serverName,
    );
  }

  /// Re-encodes [image], which leaves its metadata behind. In a browser the
  /// image picker has already redrawn it.
  static Future<Uint8List> _withoutMetadata(Uint8List image) async => kIsWeb
      ? image
      : FlutterImageCompress.compressWithList(image, quality: 90);

  /// Delete a public image, so its URL stops working.
  Future<void> deletePublicImage(String mediaId) async {
    final client = await _getClient();
    await client.deleteContent(DeleteContentRequest(mediaId: mediaId));
  }

  /// Upload raw bytes via streaming RPC.
  /// Uses multipart upload for files larger than 100MB.
  Future<FilesUploadResult> uploadBytes(
    Uint8List bytes,
    String filename,
    String mimeType, {
    void Function(double progress)? onProgress,
  }) async {
    AppLogger.debug(
      'uploadBytes: starting upload of $filename, size: ${bytes.length}, mimeType: $mimeType',
    );

    await _validateFileSize(bytes.length);

    // Use multipart upload for large files
    if (bytes.length > _multipartThreshold) {
      return _uploadBytesMultipart(bytes, filename, mimeType, onProgress);
    }

    return _uploadBytesStreaming(bytes, filename, mimeType, onProgress);
  }

  /// Upload using streaming RPC (for files < 100MB).
  Future<FilesUploadResult> _uploadBytesStreaming(
    Uint8List bytes,
    String filename,
    String mimeType,
    void Function(double progress)? onProgress, {
    MediaMetadata_Visibility? visibility,
  }) async {
    final client = await _getClient();

    Stream<UploadContentRequest> requests() async* {
      yield UploadContentRequest(
        metadata: UploadMetadata(
          contentType: mimeType,
          filename: filename,
          totalSize: Int64(bytes.length),
          visibility: visibility,
        ),
      );
      for (var sent = 0; sent < bytes.length;) {
        final end = min(sent + _uploadChunkSize, bytes.length);
        yield UploadContentRequest(
          chunk: Uint8List.sublistView(bytes, sent, end),
        );
        sent = end;
        onProgress?.call(sent / bytes.length);
      }
    }

    final response = await client.uploadContent(requests());
    final uploadUrl = contentUrlFromResponse(_baseUrl, response);

    AppLogger.debug('uploadBytes: response received: $uploadUrl');

    return FilesUploadResult(
      contentUri: uploadUrl,
      mediaId: response.mediaId,
      serverName: response.serverName,
    );
  }

  /// Upload using multipart upload (for files > 100MB).
  Future<FilesUploadResult> _uploadBytesMultipart(
    Uint8List bytes,
    String filename,
    String mimeType,
    void Function(double progress)? onProgress,
  ) async {
    final client = await _getClient();

    // Create multipart upload
    final createResponse = await client.createMultipartUpload(
      CreateMultipartUploadRequest(
        filename: filename,
        contentType: mimeType,
        totalSize: Int64(bytes.length),
      ),
    );

    final uploadId = createResponse.uploadId;
    AppLogger.debug(
      'uploadBytes: created multipart upload, uploadId: $uploadId',
    );

    // Upload parts
    final parts = <CompleteMultipartUploadRequest_Part>[];
    var bytesSent = 0;
    var partNumber = 1;

    while (bytesSent < bytes.length) {
      final end = bytesSent + multipartPartSize;
      final partEnd = end > bytes.length ? bytes.length : end;
      final partData = bytes.sublist(bytesSent, partEnd);

      final partResponse = await client.uploadMultipartPart(
        UploadMultipartPartRequest(
          uploadId: uploadId,
          partNumber: partNumber,
          content: partData,
        ),
      );

      parts.add(
        CompleteMultipartUploadRequest_Part(
          partNumber: partNumber,
          etag: partResponse.etag,
        ),
      );

      AppLogger.debug(
        'uploadBytes: uploaded part $partNumber, etag: ${partResponse.etag}',
      );

      bytesSent = partEnd;
      partNumber++;
      onProgress?.call(bytesSent / bytes.length);
    }

    // Complete multipart upload
    final completeResponse = await client.completeMultipartUpload(
      CompleteMultipartUploadRequest(uploadId: uploadId, parts: parts),
    );

    final metadata = completeResponse.metadata;
    final mediaId = metadata.mediaId;
    final uploadUrl = metadata.contentUri.isNotEmpty
        ? metadata.contentUri
        : contentUrl(_baseUrl, mediaId);

    AppLogger.debug('uploadBytes: multipart upload complete: $uploadUrl');

    return FilesUploadResult(
      contentUri: uploadUrl,
      mediaId: mediaId,
      serverName: Uri.parse(_baseUrl).host,
    );
  }

  /// Upload a thumbnail image (convenience wrapper with simpler logging).
  Future<FilesUploadResult> uploadThumbnail(
    Uint8List bytes,
    String mimeType,
  ) async {
    final result = await uploadBytes(bytes, 'thumbnail', mimeType);

    AppLogger.debug(
      'Thumbnail uploaded',
      data: {'contentUri': result.contentUri, 'size': bytes.length},
    );

    return result;
  }

  /// Validate file size against server config.
  Future<void> _validateFileSize(int fileSize) async {
    final maxSize = await _configService.getMaxUploadSize();
    if (fileSize > maxSize) {
      throw StateError(
        'File size ($fileSize bytes) exceeds maximum upload size ($maxSize bytes)',
      );
    }
  }

  /// Detect MIME type from file extension.
  String _detectMimeType(String fileName) {
    final ext = fileName.split('.').last.toLowerCase();
    return switch (ext) {
      'jpg' || 'jpeg' => 'image/jpeg',
      'png' => 'image/png',
      'gif' => 'image/gif',
      'webp' => 'image/webp',
      'heic' || 'heif' => 'image/heic',
      'mp4' => 'video/mp4',
      'mov' => 'video/quicktime',
      'avi' => 'video/x-msvideo',
      'webm' => 'video/webm',
      'mkv' => 'video/x-matroska',
      'mp3' => 'audio/mpeg',
      'wav' => 'audio/wav',
      'ogg' => 'audio/ogg',
      'm4a' => 'audio/mp4',
      'pdf' => 'application/pdf',
      'doc' => 'application/msword',
      'docx' => 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
      'txt' => 'text/plain',
      'json' => 'application/json',
      _ => 'application/octet-stream',
    };
  }
}

/// Provider for [FilesUploadService].
final filesUploadServiceProvider = Provider<FilesUploadService>((ref) {
  final configService = ref.watch(filesConfigServiceProvider);
  return FilesUploadService(
    () => ref.read(filesServiceClientProvider.future),
    configService,
  );
});
