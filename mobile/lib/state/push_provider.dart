import 'dart:async';

import 'package:flutter_riverpod/legacy.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../core/api_client.dart';
import '../core/push_service.dart';
import '../data/push_repository.dart';
import '../models/session.dart';
import 'providers.dart';

/// What the Settings screen needs to render the notification toggle.
class PushState {
  const PushState({
    this.available = false,
    this.enabled = false,
    this.busy = false,
    this.error,
  });

  /// The server serves a complete Firebase config, so the toggle makes sense.
  final bool available;

  /// Notifications are on for this device.
  final bool enabled;

  final bool busy;
  final String? error;

  PushState copyWith({
    bool? available,
    bool? enabled,
    bool? busy,
    Object? error = _unset,
  }) => PushState(
    available: available ?? this.available,
    enabled: enabled ?? this.enabled,
    busy: busy ?? this.busy,
    error: error == _unset ? this.error : error as String?,
  );

  static const _unset = Object();
}

/// Owns the per-session [PushService]. It auto-enables notifications once
/// after login when the device has no explicit choice, restores Firebase when
/// the user previously opted in, and exposes enable/disable to the UI.
class PushNotifier extends StateNotifier<PushState> {
  PushNotifier(this.ref) : super(const PushState()) {
    ref.listen<SessionState>(sessionProvider, (previous, next) {
      final before = previous?.session;
      final after = next.session;
      if (after == null) {
        _teardown();
        return;
      }
      if (before == null ||
          before.token != after.token ||
          before.serverUrl != after.serverUrl) {
        unawaited(_bootstrap(after));
      }
    }, fireImmediately: true);
  }

  final Ref ref;

  PushService? _service;
  String? _serviceKey;
  StreamSubscription<PushMessage>? _serviceSub;
  final _foreground = StreamController<PushMessage>.broadcast();

  /// Foreground messages, for the in-app banner in main.dart. Stable across
  /// sign-in changes even though the underlying PushService is recreated.
  Stream<PushMessage> get foreground => _foreground.stream;

  void _teardown() {
    _serviceSub?.cancel();
    _serviceSub = null;
    _service?.dispose();
    _service = null;
    _serviceKey = null;
    state = const PushState();
  }

  PushService _serviceFor(SessionInfo session) {
    final key = '${session.serverUrl}|${session.token}';
    if (_service != null && _serviceKey == key) return _service!;
    _serviceSub?.cancel();
    _service?.dispose();
    final dio = ref.read(authDioFactoryProvider)(
      session.serverUrl,
      session.token,
    );
    final service = PushService(
      PushRepository(dio),
      ref.read(secureStoreProvider),
    );
    _serviceSub = service.foreground.listen(_foreground.add);
    _service = service;
    _serviceKey = key;
    return service;
  }

  Future<void> _bootstrap(SessionInfo session) async {
    final service = _serviceFor(session);
    try {
      final config = await service.fetchConfig();
      if (!mounted) return;
      if (config == null || !config.usable) {
        state = PushState(
          available: false,
          enabled: await service.isEnabled(config: config),
        );
        return;
      }
      final enabled = await service.ensureEnabled(config: config);
      if (!mounted) return;
      state = PushState(available: true, enabled: enabled);
    } catch (error) {
      if (!mounted) return;
      state = PushState(error: '$error');
    }
  }

  /// Re-checks the server configuration (e.g. after enabling it in admin).
  Future<void> refresh() async {
    final session = ref.read(sessionProvider).session;
    if (session == null) {
      _teardown();
      return;
    }
    await _bootstrap(session);
  }

  Future<void> enable() => _setEnabled(true);

  Future<void> disable() => _setEnabled(false);

  /// Removes this device's token from the server for the current account on
  /// sign-out, without recording an opt-out in the device's stored choice.
  Future<void> unregister() async {
    final service = _service;
    if (service == null) return;
    await service.unregister();
  }

  Future<void> _setEnabled(bool value) async {
    final session = ref.read(sessionProvider).session;
    if (session == null) return;
    final service = _serviceFor(session);
    state = state.copyWith(busy: true, error: null);
    try {
      if (value) {
        final ok = await service.enable();
        if (!mounted) return;
        state = state.copyWith(
          busy: false,
          enabled: ok,
          available: true,
          error: ok ? null : 'Notifications could not be enabled',
        );
      } else {
        await service.disable();
        if (!mounted) return;
        state = state.copyWith(busy: false, enabled: false);
      }
    } on AppException catch (error) {
      if (!mounted) return;
      state = state.copyWith(busy: false, error: error.message);
    } catch (error) {
      if (!mounted) return;
      state = state.copyWith(busy: false, error: '$error');
    }
  }

  @override
  void dispose() {
    _serviceSub?.cancel();
    _service?.dispose();
    _foreground.close();
    super.dispose();
  }
}

final pushProvider = StateNotifierProvider<PushNotifier, PushState>(
  (ref) => PushNotifier(ref),
);
