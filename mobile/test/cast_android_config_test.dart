import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

void main() {
  final manifest = File('android/app/src/main/AndroidManifest.xml')
      .readAsStringSync();
  final gradle = File('android/app/build.gradle.kts').readAsStringSync();
  final mainActivity = File(
    'android/app/src/main/kotlin/xyz/vandijke/immich_swipe/MainActivity.kt',
  ).readAsStringSync();
  final bridge = File(
    'android/app/src/main/kotlin/xyz/vandijke/immich_swipe/cast/CastBridge.kt',
  ).readAsStringSync();
  final optionsProvider = File(
    'android/app/src/main/kotlin/xyz/vandijke/immich_swipe/cast/CastOptionsProvider.kt',
  ).readAsStringSync();

  test('manifest declares Cast permissions and options provider', () {
    expect(manifest, contains('android.permission.ACCESS_NETWORK_STATE'));
    expect(manifest, contains('android.permission.ACCESS_WIFI_STATE'));
    expect(
      manifest,
      contains(
        'com.google.android.gms.cast.framework.OPTIONS_PROVIDER_CLASS_NAME',
      ),
    );
    expect(manifest, contains('xyz.vandijke.immich_swipe.cast.CastOptionsProvider'));
    expect(manifest, isNot(contains('ACCESS_FINE_LOCATION_CAST')));
  });

  test(
    'gradle pins play-services-cast-framework and generates receiver ID',
    () {
      expect(
        gradle,
        contains('com.google.android.gms:play-services-cast-framework:22.3.1'),
      );
      expect(gradle, contains('CAST_RECEIVER_APP_ID'));
      expect(gradle, contains('CC1AD845'));
      expect(gradle, contains('cast_receiver_app_id'));
    },
  );

  test('MainActivity attaches CastBridge to the Flutter engine', () {
    expect(mainActivity, contains('configureFlutterEngine'));
    expect(mainActivity, contains('CastBridge.attach'));
  });

  test('CastBridge wires Cast SDK and channels', () {
    expect(bridge, contains('CastContext.getSharedInstance'));
    expect(bridge, contains('GoogleApiAvailability'));
    expect(bridge, contains('SessionManagerListener<CastSession>'));
    expect(bridge, contains('RemoteMediaClient'));
    expect(bridge, contains('CALLBACK_FLAG_REQUEST_DISCOVERY'));
    expect(bridge, contains('categoryForCast'));
    expect(bridge, contains('selectRoute'));
    expect(bridge, contains('xyz.vandijke.immich_swipe.cast'));
    expect(bridge, contains('MediaMetadata.MEDIA_TYPE_PHOTO'));
    expect(bridge, contains('MediaMetadata.MEDIA_TYPE_MOVIE'));
    expect(bridge, contains('setAutoplay(true)'));
  });

  test('options provider defaults to the Default Media Receiver', () {
    expect(optionsProvider, contains('CC1AD845'));
    expect(optionsProvider, contains('cast_receiver_app_id'));
  });
}
