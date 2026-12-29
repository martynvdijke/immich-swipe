import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

void main() {
  final manifest =
      File('android/app/src/main/AndroidManifest.xml').readAsStringSync();
  final gradle = File('android/app/build.gradle.kts').readAsStringSync();
  final networkSecurityConfig =
      File('android/app/src/main/res/xml/network_security_config.xml')
          .readAsStringSync();

  test('manifest grants INTERNET', () {
    expect(manifest, contains('android.permission.INTERNET'));
  });

  test('manifest permits self-hosted cleartext HTTP', () {
    expect(
      manifest,
      contains('android:networkSecurityConfig="@xml/network_security_config"'),
    );
    expect(networkSecurityConfig, contains('cleartextTrafficPermitted="true"'));
  });

  test('manifest caps legacy storage permission at API 29 for gallery saves', () {
    final storagePermission = RegExp(
      r'<uses-permission[^>]*android\.permission\.WRITE_EXTERNAL_STORAGE[^>]*>',
      dotAll: true,
    ).firstMatch(manifest)?.group(0);
    expect(storagePermission, isNotNull,
        reason: 'WRITE_EXTERNAL_STORAGE is needed for gallery saves on Android 9 and below');
    expect(storagePermission, contains('android:maxSdkVersion="29"'),
        reason: 'Android 10+ writes to the gallery through MediaStore and needs no storage permission');
    expect(manifest, isNot(contains('android.permission.CAMERA')),
        reason: 'saving reviewed pictures must not request camera access');
    expect(manifest, isNot(contains('READ_EXTERNAL_STORAGE')),
        reason: 'the app only writes pictures to the gallery, it never reads the device library');
  });

  test('release build wires key.properties signing with a debug fallback', () {
    expect(gradle, contains('key.properties'));
    expect(gradle, contains('releaseSigningConfig'));
    expect(gradle, contains('signingConfigs.getByName("debug")'));
    expect(gradle, contains('create("release")'));
  });
}
