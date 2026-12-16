import 'package:flutter_test/flutter_test.dart';
import 'package:stawi/features/settings/ui/delete_account_dialog.dart';

void main() {
  test('the deletion request names the account and reads as plain text', () {
    final uri = deletionRequestUri(account: '+256700000000');
    expect(uri.scheme, 'mailto');
    expect(uri.path, accountDeletionEmail);
    expect(uri.toString(), isNot(contains('+256')));
    expect(uri.toString(), contains('Delete%20my%20Stawi%20account'));
    expect(uri.queryParameters['body'], contains('+256700000000'));
  });
}
