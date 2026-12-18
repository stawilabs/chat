import 'package:connectrpc/connect.dart' as connect;
import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/core/sync/resume_resync.dart';
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

void main() {
  group('isResyncSignal', () {
    test('is true for the gateway FAILED_PRECONDITION stream error', () {
      final response = pb.StreamResponse(
        error: pb.ErrorDetail(
          code: connect.Code.failedPrecondition.value,
          message: 'resume token could not be replayed',
        ),
      );
      expect(isResyncSignal(response), isTrue);
    });

    test('is false for other stream errors and for messages', () {
      expect(
        isResyncSignal(
          pb.StreamResponse(
            error: pb.ErrorDetail(code: connect.Code.internal.value),
          ),
        ),
        isFalse,
      );
      expect(
        isResyncSignal(pb.StreamResponse(message: pb.RoomEvent(id: 'e1'))),
        isFalse,
      );
    });
  });

  group('isResumeRefusal', () {
    test('is true for FAILED_PRECONDITION whatever its message says', () {
      expect(
        isResumeRefusal(
          connect.ConnectException(
            connect.Code.failedPrecondition,
            'resume token is invalid or expired; perform a full sync',
          ),
        ),
        isTrue,
      );
    });

    test('is false for authentication failures and other errors', () {
      expect(
        isResumeRefusal(
          connect.ConnectException(connect.Code.unauthenticated, 'jwt expired'),
        ),
        isFalse,
      );
      expect(isResumeRefusal(StateError('connection closed')), isFalse);
    });
  });
}
