# Android push notifications (FCM)

The Flutter app in `mobile/` can receive push notifications through Firebase
Cloud Messaging (FCM HTTP v1). The Firebase configuration is served by the Go
backend at runtime, so the app ships **without** a `google-services.json` and
without the `com.google.gms.google-services` Gradle plugin: the same APK works
against any instance whose admin configured Firebase.

The server-side credential (service-account JSON) is used only to mint OAuth2
tokens for sending; it never reaches the app.

## 1. Create the Firebase project

1. Open the [Firebase console](https://console.firebase.google.com/) and create
   (or reuse) a project. Note the **project ID**.
2. Add an **Android app** with package name `xyz.vandijke.immich_swipe` (the
   `applicationId` in `mobile/android/app/build.gradle.kts`). A mismatch makes
   tokens fail with `INVALID_ARGUMENT`.
3. In **Project settings → General**, open the Android app and copy:
   - API key,
   - App ID (looks like `1:1234567890:android:abcdef`),
   - Messaging sender ID.
4. In **Project settings → Service accounts**, click *Generate new private key*
   and download the JSON file. Keep it secret; it can send notifications to
   every install of this project.

## 2. Configure the server

Push settings are stored in the SQLite database used for sessions, so
`IMMICH_SESSIONS_DB` must be set (push is reported as unavailable without it).

Sign in to Immich Swipe, open **Settings**, and fill in the **Android push
(FCM)** section:

| Field | Value |
|---|---|
| Enable push notifications | on |
| Firebase project ID | the project ID from step 1 |
| Firebase API key | the Android app's API key |
| Firebase app ID | the Android app's App ID |
| Firebase messaging sender ID | the Android app's sender ID |
| Service account JSON | paste the downloaded JSON (write-only; it is never shown again) |

Saving an empty service-account field keeps the stored one; use the *Clear*
checkbox to remove it. Enabling push validates that every field is present.

## 3. Endpoints the app uses

The app talks to the same backend it already uses, with its normal session
token (`Authorization: Bearer <swipe-session>`):

```
GET    /api/push/config    -> {"enabled":true,"firebase":{...}}   (public)
POST   /api/push/devices   {"token":"<fcm-token>","platform":"android",
                            "device_name":"...","app_version":"..."}  -> 201
DELETE /api/push/devices   {"token":"<fcm-token>"}                    -> 204
```

Registration happens when the user turns notifications on in the app, on every
token refresh, and after a restart while the choice is stored. Unregistration
happens when the user turns notifications off. Deleting the local account also
removes its device tokens.

`GET /api/push/config` is public because it only exposes the Firebase client
values that are embedded in every Android build.

## 4. Test delivery

1. Build/install the app, sign in, open **Settings**, and turn on **Push
   notifications**. Accept the Android 13+ permission prompt.
2. Back in the web UI's **Settings → Android push (FCM)**, click **Send test
   notification**. The response reports how many devices were reached.
3. Confirm all three app states:
   - foreground → in-app SnackBar,
   - background → system notification in the tray,
   - terminated → displayed in the tray; tapping opens the app.
4. To test without the admin action, use the Firebase console
   (*Messaging → Send test message*) with the device's FCM token.

## 5. Known limitations

- **Android only.** iOS/APNs is out of scope; the iOS build is unaffected.
- **No per-user targeting yet.** A test notification goes to every registered
  device. Device rows store the registering user name and server URL, so a
  per-user send is a small follow-up.
- **Token pruning is reactive.** Tokens FCM reports as `UNREGISTERED` /
  `NOT_FOUND` are disabled on the next send.
- **Foreground display is a SnackBar.** Android draws the tray notification
  itself when the app is not in the foreground.
- The service-account JSON is stored unencrypted in the same SQLite file as the
  Immich credentials (the repo has no encryption-at-rest pattern); protect that
  file like any other secret.
