/// The server's answer to `GET /api/push/config`.
///
/// The Firebase client configuration is handed over at runtime instead of being
/// baked into the build, so the app ships without a google-services.json.
class PushConfig {
  const PushConfig({
    required this.enabled,
    this.apiKey = '',
    this.appId = '',
    this.messagingSenderId = '',
    this.projectId = '',
  });

  /// The server's master switch for Android push.
  final bool enabled;

  final String apiKey;
  final String appId;
  final String messagingSenderId;
  final String projectId;

  /// Push can only start when the server switched it on and supplied every
  /// field Firebase needs; a half-filled answer is treated as absent.
  bool get usable =>
      enabled &&
      apiKey.isNotEmpty &&
      appId.isNotEmpty &&
      messagingSenderId.isNotEmpty &&
      projectId.isNotEmpty;

  factory PushConfig.fromJson(Map<String, dynamic> json) {
    final firebase = json['firebase'];
    final map = firebase is Map ? firebase : const <String, dynamic>{};
    String stringOf(Object? value) => value?.toString().trim() ?? '';
    return PushConfig(
      enabled: json['enabled'] as bool? ?? false,
      apiKey: stringOf(map['api_key']),
      appId: stringOf(map['app_id']),
      messagingSenderId: stringOf(map['messaging_sender_id']),
      projectId: stringOf(map['project_id']),
    );
  }
}
