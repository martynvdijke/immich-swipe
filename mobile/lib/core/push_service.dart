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
    final title =
        notification?.title ?? data['title']?.toString() ?? 'Immich Swipe';
    final body = notification?.body ?? data['body']?.toString() ?? '';
    return PushMessage(title: title, body: body);
  }
}

/// Firebase operations used by [PushService], behind a seam so tests can
/// exercise the notification-choice logic without a Firebase project.
@visibleForTesting
abstract class PushPlatform {
  bool get isReady;
  Stream<RemoteMessage> get onMessage;
  Stream<RemoteMessage> get onMessageOpenedApp;
  Stream<String> get onTokenRefresh;
  Future<void> initialize(PushConfig config);
  Future<AuthorizationStatus> requestPermission();
  Future<String?> getToken();
  Future<void> deleteToken();
}

class _FirebasePushPlatform implements PushPlatform {
  const _FirebasePushPlatform();

  @override
  bool get isReady => Firebase.apps.isNotEmpty;

  @override
  Stream<RemoteMessage> get onMessage => FirebaseMessaging.onMessage;

  @override
  Stream<RemoteMessage> get onMessageOpenedApp =>
      FirebaseMessaging.onMessageOpenedApp;

  @override
  Stream<String> get onTokenRefresh {
    // ignore: deprecated_member_use
    return FirebaseMessaging.instance.onTokenRefresh;
  }

  @override
  Future<void> initialize(PushConfig config) async {
    await Firebase.initializeApp(
      options: FirebaseOptions(
        apiKey: config.apiKey,
        appId: config.appId,
        messagingSenderId: config.messagingSenderId,
        projectId: config.projectId,
      ),
    );
  }

  @override
  Future<AuthorizationStatus> requestPermission() async {
    final settings = await FirebaseMessaging.instance.requestPermission();
    return settings.authorizationStatus;
  }

  @override
  Future<String?> getToken() async {
    // The backend registers FCM registration tokens, which the newer
    // FID-based API does not return.
    // ignore: deprecated_member_use
    return FirebaseMessaging.instance.getToken();
  }

  @override
  Future<void> deleteToken() async {
    // ignore: deprecated_member_use
    await FirebaseMessaging.instance.deleteToken();
  }
}

/// Starts Firebase Cloud Messaging from configuration fetched at runtime, so
/// no google-services.json is needed in the build.
class PushService {
  PushService(this._repository, this._store, {PushPlatform? platform})
    : _platform = platform ?? const _FirebasePushPlatform();

  final PushRepository _repository;
  final SecureStore _store;
  final PushPlatform _platform;

  final _foreground = StreamController<PushMessage>.broadcast();

  StreamSubscription<RemoteMessage>? _foregroundSub;
  StreamSubscription<RemoteMessage>? _openedSub;
  StreamSubscription<String>? _tokenRefreshSub;
  Future<bool>? _starting;
  Future<bool>? _ensuring;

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

  /// The persisted notification choice: true = opted in, false = explicitly
  /// opted out, null = never chosen.
  Future<bool?> _readChoice() => _store.readNotificationsEnabled();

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
  Future<bool> prepare({PushConfig? config}) async {
    if (await _readChoice() != true) return false;
    if (_platform.isReady) {
      _listen();
      // Re-register for the current session: the same installation may have
      // signed in as a different user since Firebase started.
      final existing = await _token();
      if (existing != null) unawaited(_register(existing));
      return true;
    }
    final resolved = config ?? await fetchConfig();
    if (resolved == null || !resolved.usable) return false;
    if (!await _initialize(resolved)) return false;
    final token = await _token();
    if (token != null) unawaited(_register(token));
    return true;
  }

  /// Turns notifications on: starts Firebase, asks for permission, registers
  /// this device's token and remembers the choice. A denied permission is an
  /// explicit opt-out, so it is remembered as false and not asked again on the
  /// next login.
  Future<bool> enable({PushConfig? config}) async {
    final resolved = config ?? await fetchConfig();
    if (resolved == null || !resolved.usable) return false;
    if (!await _initialize(resolved)) return false;

    try {
      final status = await _platform.requestPermission();
      if (status == AuthorizationStatus.denied) {
        await _store.writeNotificationsEnabled(false);
        return false;
      }
    } catch (error) {
      debugPrint('Notification permission could not be requested: $error');
    }

    final token = await _token();
    if (token == null) return false;
    if (!await _register(token)) return false;
    await _store.writeNotificationsEnabled(true);
    return true;
  }

  /// Turns notifications on once after login unless the user has an explicit
  /// choice: false stays off without prompting, true restores Firebase, null
  /// runs the full enable flow. Concurrent callers share one attempt.
  Future<bool> ensureEnabled({PushConfig? config}) {
    final pending = _ensuring;
    if (pending != null) return pending;
    final future = _ensureEnabled(config);
    _ensuring = future;
    void clear() {
      if (identical(_ensuring, future)) _ensuring = null;
    }

    future.then((_) => clear(), onError: (_) => clear());
    return future;
  }

  Future<bool> _ensureEnabled(PushConfig? config) async {
    final choice = await _readChoice();
    if (choice == false) return false;
    if (choice == true) return prepare(config: config);
    return enable(config: config);
  }

  /// Removes this device's token from the server without changing the stored
  /// notification choice. Used on sign-out, so the next account re-registers
  /// the same installation when notifications stay opted in.
  Future<void> unregister() async {
    final token = await _token();
    if (token == null) return;
    try {
      await _repository.unregisterDevice(token);
    } catch (error) {
      debugPrint('Push token could not be removed from the server: $error');
    }
  }

  /// Turns notifications off: removes the token from the server and from
  /// Firebase, then remembers the explicit opt-out.
  Future<void> disable() async {
    await unregister();
    await _tokenRefreshSub?.cancel();
    _tokenRefreshSub = null;
    try {
      if (_platform.isReady) await _platform.deleteToken();
    } catch (error) {
      debugPrint('Push token could not be deleted: $error');
    }
    await _store.writeNotificationsEnabled(false);
  }

  /// The stored choice, but only true while the server still offers push.
  Future<bool> isEnabled({PushConfig? config}) async {
    if (await _readChoice() != true) return false;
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
      await _platform.initialize(config);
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
    return true;
  }

  void _listen() {
    _foregroundSub ??= _platform.onMessage.listen(
      (message) => _foreground.add(PushMessage.fromRemoteMessage(message)),
    );
    _openedSub ??= _platform.onMessageOpenedApp.listen((message) {
      debugPrint('Push notification opened: ${message.messageId}');
    });
    _tokenRefreshSub ??= _platform.onTokenRefresh.listen(
      (token) => unawaited(_register(token)),
    );
  }

  Future<String?> _token() async {
    if (!_platform.isReady) return null;
    try {
      final token = await _platform.getToken();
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
