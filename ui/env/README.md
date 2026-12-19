# Build environment files

`staging.json` and `production.json` are passed with
`--dart-define-from-file=env/<env>.json`. The keys are listed (and checked by
`test/unit/core/networking/env_files_test.dart`) against
`lib/core/networking/api_config.dart`.

## OVERDO_BOT_PROFILE_ID

The Overdo service's profile id; it owns each person's Overdo room. It is
set for staging (the testers' build) and empty for production until testers have
proved it. Empty hides the "Overdo" entry in the new-chat screen.

Release gate: set it only after the sign-in client (`OAUTH2_CLIENT_ID`) is
allowed the audience `https://api.stawi.org/overdo`. Setting it makes the app
request that audience at sign-in, and sign-in is refused while the client does
not allow it. People already signed in hold tokens without the audience and see
"Please sign out and back in to use Overdo." until they sign in again.

`OVERDO_API` is the Overdo API origin (default `https://api.stawi.org/overdo`).
