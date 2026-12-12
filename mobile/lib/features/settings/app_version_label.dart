import 'package:flutter/material.dart';
import 'package:package_info_plus/package_info_plus.dart';

/// Quiet footer line with the installed app version.
///
/// The version is read from the platform package at runtime, so it always
/// matches the build that is actually installed rather than a hardcoded value.
class AppVersionLabel extends StatefulWidget {
  const AppVersionLabel({super.key});

  @override
  State<AppVersionLabel> createState() => _AppVersionLabelState();
}

class _AppVersionLabelState extends State<AppVersionLabel> {
  late final Future<PackageInfo> _info = PackageInfo.fromPlatform();

  @override
  Widget build(BuildContext context) {
    return FutureBuilder<PackageInfo>(
      future: _info,
      builder: (context, snapshot) {
        final info = snapshot.data;
        if (info == null) return const SizedBox.shrink();
        final label = 'Version ${info.version} (${info.buildNumber})';
        final theme = Theme.of(context);
        return Semantics(
          label: label,
          child: Text(
            label,
            textAlign: TextAlign.center,
            style: theme.textTheme.bodySmall?.copyWith(
              color: theme.colorScheme.onSurfaceVariant,
            ),
          ),
        );
      },
    );
  }
}
