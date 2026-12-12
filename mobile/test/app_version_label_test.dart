import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:immich_swipe/features/settings/app_version_label.dart';
import 'package:package_info_plus/package_info_plus.dart';

void main() {
  testWidgets('AppVersionLabel shows the installed version', (tester) async {
    PackageInfo.setMockInitialValues(
      appName: 'Immich Swipe',
      packageName: 'xyz.vandijke.immich_swipe',
      version: '1.20.4',
      buildNumber: '177',
      buildSignature: '',
    );

    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: AppVersionLabel())),
    );
    await tester.pumpAndSettle();

    expect(find.text('Version 1.20.4 (177)'), findsOneWidget);
  });
}
