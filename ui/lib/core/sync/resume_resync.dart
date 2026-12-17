import 'package:connectrpc/connect.dart' as connect;
import 'package:stawi_api_chat/stawi_api_chat.dart' as pb;

/// Whether [response] is the gateway telling this device that its resume
/// token could not be replayed: the stream stays open, but the device must
/// drop the token and fetch its rooms' history again.
bool isResyncSignal(pb.StreamResponse response) =>
    response.hasError() &&
    response.error.code == connect.Code.failedPrecondition.value;

/// Whether [error], ending a stream, is a gateway refusing the resume token
/// (gateways that reject the connection rather than signal a resync). It is
/// never an authentication failure, and retrying with the same token fails
/// the same way.
bool isResumeRefusal(Object error) =>
    error is connect.ConnectException &&
    error.code == connect.Code.failedPrecondition;
