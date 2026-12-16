/// Public addresses the app shows or opens.
library;

const playStoreUrl =
    'https://play.google.com/store/apps/details?id=org.stawi.chat';
const termsUrl = 'https://stawi.org/legal/terms/';
const privacyPolicyUrl = 'https://stawi.org/legal/privacy/';
const supportEmail = 'hello@stawi.org';

/// A `mailto:` link with its subject and body filled in.
Uri mailTo(String address, {required String subject, String body = ''}) =>
    // Uri's query encoder writes spaces as "+", which mail apps show literally.
    Uri.parse(
      'mailto:$address'
      '?subject=${Uri.encodeComponent(subject)}'
      '&body=${Uri.encodeComponent(body)}',
    );
