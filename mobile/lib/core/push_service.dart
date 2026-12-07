import 'dart:async';

import 'package:firebase_core/firebase_core.dart';
import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter/foundation.dart';

import '../data/push_repository.dart';
import '../models/push_config.dart';
import 'secure_store.dart';

/// The app version, passed by the Flutter tool from pubspec.yaml. Used only as
/// a label in the server's device list.
const String _appVersion = String.fromEnvironment(
  'FLUTTER_BUILD_NAME',
  defaultValue: 'unknown',
);

/// Registered before `runApp`. A notification message is drawn by the system
/// tray; data messages are handled when the app opens, so the handler only
/// logs.
@pragma('vm:entry-point')
Future<void> firebaseMessagingBackgroundHandler(RemoteMessage message) async {
  debugPrint('Push message received in the background: ${message.messageId}');
}

/// A foreground push, flattened for the in-app banner.
class PushMessage {
  const PushMessage({required this.title, required this.body});
  final String title;
  final String body;

  factory PushMessage.fromRemoteMessage(RemoteMessage message) {
    final notification = message.notification;
    final data = message.data;
    final title = notification?.title ?? data['title']?.toString() ?? 'Immich Swipe';
    final body = notification?.body ?? data['body']?.toString() ?? '';
    return PushMessage(title: title, body: body);
  }
}

/// Starts Firebase Cloud Messaging from configuration fetched at runtime, so
/// no google-services.json is needed in the build.
class PushService {
  PushService(this._repository, this._store);

  final PushRepository _repository;
  final SecureStore _store;

  final _foreground = StreamController<PushMessage>.broadcast();

  StreamSubscription<RemoteMessage>? _foregroundSub;
  StreamSubscription<RemoteMessage>? _openedSub;
  StreamSubscription<String>? _tokenRefreshSub;
  Future<bool>? _starting;

  /// Messages that arrive while the app is in the foreground.
  Stream<PushMessage> get foreground => _foreground.stream;

  String get platform => switch (defaultTargetPlatform) {
        TargetPlatform.android => 'android',
        TargetPlatform.iOS => 'ios',
        _ => defaultTargetPlatform.name.toLowerCase(),
      };

  String get deviceName => switch (defaultTargetPlatform) {
        TargetPlatform.android => 'Android device',
        TargetPlatform.iOS => 'iPhone',
        _ => defaultTargetPlatform.name,
      };

  /// Reads `/push/config`; a missing or unreachable endpoint means push is not
  /// offered on this server, which is never an error the UI has to show.
  Future<PushConfig?> fetchConfig() async {
    try {
      return await _repository.getConfig();
    } catch (error) {
      debugPrint('Push configuration could not be read: $error');
      return null;
    }
  }

  /// Restores Firebase for a device that had notifications switched on, so
  /// token rotation keeps working after a restart.
  Future<bool> prepare() async {
    if (Firebase.apps.isNotEmpty) {
      _listen();
      // Re-register for the current session: the same installation may have
      // signed in as a different user since Firebase started.
      final existing = await _token();
      if (existing != null) unawaited(_register(existing));
      return true;
    }
    if (!await _store.readNotificationsEnabled()) return false;
    final config = await fetchConfig();
    if (config == null || !config.usable) return false;
    return _initialize(config);
  }

  /// Turns notifications on: starts Firebase, asks for permission, registers
  /// this device's token and remembers the choice.
  Future<bool> enable() async {
    final config = await fetchConfig();
    if (config == null || !config.usable) return false;
    if (!await _initialize(config)) return false;

    try {
      await FirebaseMessaging.instance.requestPermission();
    } catch (error) {
      debugPrint('Notification permission could not be requested: $error');
    }

    final token = await _token();
    if (token == null) return false;
    if (!await _register(token)) return false;
    await _store.writeNotificationsEnabled(true);
    return true;
  }

  /// Turns notifications off: removes the token from the server and from
  /// Firebase, then remembers the choice.
  Future<void> disable() async {
    final token = await _token();
    if (token != null) {
      try {
        await _repository.unregisterDevice(token);
      } catch (error) {
        debugPrint('Push token could not be removed from the server: $error');
      }
    }
    await _tokenRefreshSub?.cancel();
    _tokenRefreshSub = null;
    try {
      if (Firebase.apps.isNotEmpty) {
        // The backend registers FCM registration tokens, which the newer
        // FID-based API does not return.
        // ignore: deprecated_member_use
        await FirebaseMessaging.instance.deleteToken();
      }
    } catch (error) {
      debugPrint('Push token could not be deleted: $error');
    }
    await _store.writeNotificationsEnabled(false);
  }

  /// The stored choice, but only true while the server still offers push.
  Future<bool> isEnabled({PushConfig? config}) async {
    if (!await _store.readNotificationsEnabled()) return false;
    final resolved = config ?? await fetchConfig();
    return resolved?.usable ?? false;
  }

  void dispose() {
    _foregroundSub?.cancel();
    _openedSub?.cancel();
    _tokenRefreshSub?.cancel();
    _foreground.close();
  }

  Future<bool> _initialize(PushConfig config) {
    final pending = _starting;
    if (pending != null) return pending;
    final future = _start(config);
    _starting = future;
    return future;
  }

  Future<bool> _start(PushConfig config) async {
    try {
      await Firebase.initializeApp(
        options: FirebaseOptions(
          apiKey: config.apiKey,
          appId: config.appId,
          messagingSenderId: config.messagingSenderId,
          projectId: config.projectId,
        ),
      );
    } on FirebaseException catch (error) {
      // A second call while the first one still runs is harmless.
      if (error.code != 'duplicate-app') {
        debugPrint('Firebase could not start: ${error.message ?? error.code}');
        _starting = null;
        return false;
      }
    } catch (error) {
      debugPrint('Firebase could not start: $error');
      _starting = null;
      return false;
    }

    _listen();
    final token = await _token();
    if (token != null) unawaited(_register(token));
    return true;
  }

  void _listen() {
    _foregroundSub ??= FirebaseMessaging.onMessage.listen(
      (message) => _foreground.add(PushMessage.fromRemoteMessage(message)),
    );
    _openedSub ??= FirebaseMessaging.onMessageOpenedApp.listen((message) {
      debugPrint('Push notification opened: ${message.messageId}');
    });
    // ignore: deprecated_member_use
    _tokenRefreshSub ??= FirebaseMessaging.instance.onTokenRefresh.listen(
      (token) => unawaited(_register(token)),
    );
  }

  Future<String?> _token() async {
    if (Firebase.apps.isEmpty) return null;
    try {
      // ignore: deprecated_member_use
      final token = await FirebaseMessaging.instance.getToken();
      final value = token?.trim() ?? '';
      return value.isEmpty ? null : value;
    } catch (error) {
      debugPrint('Push token could not be read: $error');
      return null;
    }
  }

  Future<bool> _register(String token) async {
    try {
      await _repository.registerDevice(
        token: token,
        platform: platform,
        deviceName: deviceName,
        appVersion: _appVersion,
      );
      return true;
    } catch (error) {
      debugPrint('Push token could not be registered: $error');
      return false;
    }
  }
}
