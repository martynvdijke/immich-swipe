import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'cast_models.dart';

const String castMethodChannelName = 'xyz.vandijke.immich_swipe.cast';
const String castDevicesChannelName = 'xyz.vandijke.immich_swipe.cast/devices';
const String castStateChannelName = 'xyz.vandijke.immich_swipe.cast/state';
const String castMediaStatusChannelName =
    'xyz.vandijke.immich_swipe.cast/media_status';

/// The platform Cast bridge. Kept behind an interface so tests can either
/// fake the method/event channels or substitute the platform outright.
abstract class CastPlatform {
  Future<bool> isAvailable();
  Future<void> startDiscovery();
  Future<void> stopDiscovery();
  Future<void> selectDevice(String deviceId);
  Future<void> disconnect();
  Future<void> loadMedia(CastMediaRequest request);

  Stream<List<CastDevice>> get devices;
  Stream<CastSessionStatus> get state;
  Stream<CastMediaStatus> get mediaStatus;

  void dispose();
}

/// Channel-backed bridge to the Android CastBridge (Cast SDK).
class ChannelCastPlatform implements CastPlatform {
  ChannelCastPlatform({
    MethodChannel methodChannel = const MethodChannel(castMethodChannelName),
    EventChannel devicesChannel = const EventChannel(castDevicesChannelName),
    EventChannel stateChannel = const EventChannel(castStateChannelName),
    EventChannel mediaStatusChannel = const EventChannel(
      castMediaStatusChannelName,
    ),
  }) : // ignore: prefer_initializing_formals
       _method = methodChannel,
       // ignore: prefer_initializing_formals
       _devicesChannel = devicesChannel,
       // ignore: prefer_initializing_formals
       _stateChannel = stateChannel,
       // ignore: prefer_initializing_formals
       _mediaStatusChannel = mediaStatusChannel;

  final MethodChannel _method;
  final EventChannel _devicesChannel;
  final EventChannel _stateChannel;
  final EventChannel _mediaStatusChannel;

  @override
  Future<bool> isAvailable() async {
    final result = await _method.invokeMethod<bool>('isAvailable');
    return result ?? false;
  }

  @override
  Future<void> startDiscovery() => _method.invokeMethod<void>('startDiscovery');

  @override
  Future<void> stopDiscovery() => _method.invokeMethod<void>('stopDiscovery');

  @override
  Future<void> selectDevice(String deviceId) =>
      _method.invokeMethod<void>('selectDevice', {'deviceId': deviceId});

  @override
  Future<void> disconnect() => _method.invokeMethod<void>('disconnect');

  @override
  Future<void> loadMedia(CastMediaRequest request) =>
      _method.invokeMethod<void>('loadMedia', request.toMap());

  @override
  Stream<List<CastDevice>> get devices =>
      _devicesChannel.receiveBroadcastStream().map(
        (event) => event is List
            ? event
                  .map(CastDevice.fromMap)
                  .where((device) => device.id.isNotEmpty)
                  .toList(growable: false)
            : const <CastDevice>[],
      );

  @override
  Stream<CastSessionStatus> get state =>
      _stateChannel.receiveBroadcastStream().map(CastSessionStatus.fromMap);

  @override
  Stream<CastMediaStatus> get mediaStatus =>
      _mediaStatusChannel.receiveBroadcastStream().map(CastMediaStatus.fromMap);

  @override
  void dispose() {}
}

/// App-level Cast sender state: availability, discovery, session, and media
/// loading with a sequence token that discards stale load failures.
class CastService extends ChangeNotifier {
  CastService(this._platform);

  final CastPlatform _platform;
  final List<StreamSubscription<dynamic>> _subscriptions = [];

  Future<void>? _initializing;
  bool _available = false;
  bool _initialized = false;
  List<CastDevice> _devices = const [];
  CastSessionStatus _session = const CastSessionStatus();
  CastMediaStatus? _mediaStatus;
  CastMediaRequest? _media;
  String _error = '';
  int _errorSeq = 0;
  int _loadSequence = 0;
  bool _disposed = false;

  bool get available => _available;
  bool get initialized => _initialized;
  List<CastDevice> get devices => _devices;
  CastSessionStatus get session => _session;
  CastMediaRequest? get currentMedia => _media;

  CastState get state => CastState(
    available: _available,
    initialized: _initialized,
    devices: _devices,
    session: _session,
    mediaStatus: _mediaStatus,
    error: _error,
    errorSeq: _errorSeq,
  );

  /// Checks platform availability once. Never throws: a missing bridge or
  /// unavailable Play services simply leaves Cast hidden.
  Future<void> init() => _initializing ??= _init();

  Future<void> _init() async {
    bool available = false;
    try {
      available = await _platform.isAvailable();
    } catch (_) {
      available = false;
    }
    if (_disposed) return;
    _available = available;
    _initialized = true;
    if (available) {
      _subscriptions.add(
        _platform.devices.listen(_onDevices, onError: (Object _) {}),
      );
      _subscriptions.add(
        _platform.state.listen(_onSessionStatus, onError: (Object _) {}),
      );
      _subscriptions.add(
        _platform.mediaStatus.listen(_onMediaStatus, onError: (Object _) {}),
      );
    }
    _notify();
  }

  /// Starts scanning for Cast devices. No-op when Cast is unavailable.
  Future<void> startDiscovery() async {
    if (!_available) return;
    try {
      await _platform.startDiscovery();
    } catch (_) {
      _reportError('Could not search for Cast devices');
    }
  }

  /// Stops scanning; discovered devices are cleared by the platform.
  Future<void> stopDiscovery() async {
    if (!_available) return;
    try {
      await _platform.stopDiscovery();
    } catch (_) {
      // Discovery teardown is best-effort.
    }
  }

  /// Connects to a discovered device. The platform reports the session state
  /// through the `state` event channel.
  Future<void> selectDevice(CastDevice device) async {
    if (!_available) return;
    if (_session.state == CastConnectionState.connected &&
        _session.deviceName == device.name) {
      return;
    }
    _session = CastSessionStatus(
      state: CastConnectionState.connecting,
      deviceName: device.name,
    );
    _notify();
    try {
      await _platform.selectDevice(device.id);
    } catch (_) {
      if (_disposed) return;
      _session = CastSessionStatus(
        state: CastConnectionState.failed,
        deviceName: device.name,
      );
      _reportError('Could not connect to ${device.name}');
    }
  }

  /// Ends the current Cast session.
  Future<void> disconnect() async {
    if (!_available) return;
    _loadSequence++;
    try {
      await _platform.disconnect();
      if (_disposed) return;
      _session = const CastSessionStatus();
      _mediaStatus = null;
      _notify();
    } catch (_) {
      _reportError('Could not stop casting');
    }
  }

  /// Sets the item that should be displayed.
  ///
  /// While connected this immediately reloads the receiver; while connecting
  /// it is remembered and loaded once the session becomes connected. Later
  /// changes supersede an in-flight load through the sequence token.
  void setMedia(CastMediaRequest? media) {
    if (media == _media) return;
    _media = media;
    if (media == null) {
      // Invalidate any in-flight load for the item we just left.
      _loadSequence++;
      return;
    }
    if (_session.state == CastConnectionState.connected) {
      unawaited(_load(media));
    }
  }

  Future<void> _load(CastMediaRequest media) async {
    final token = ++_loadSequence;
    try {
      await _platform.loadMedia(media);
    } catch (_) {
      if (_disposed || token != _loadSequence) return;
      if (_session.state != CastConnectionState.connected) return;
      _reportError('Could not cast this item');
    }
  }

  void _onDevices(List<CastDevice> devices) {
    if (_disposed) return;
    _devices = List<CastDevice>.unmodifiable(devices);
    _notify();
  }

  void _onSessionStatus(CastSessionStatus status) {
    if (_disposed) return;
    final previous = _session.state;
    _session = status;
    if (status.error.trim().isNotEmpty) {
      _error = status.error.trim();
      _errorSeq++;
    }
    if (status.state == CastConnectionState.connected) {
      if (previous != CastConnectionState.connected &&
          status.error.trim().isEmpty) {
        _error = '';
      }
      if (previous != CastConnectionState.connected && _media != null) {
        unawaited(_load(_media!));
      }
    } else {
      if (previous == CastConnectionState.connected) {
        _loadSequence++;
      }
      if (status.state == CastConnectionState.failed &&
          status.error.trim().isEmpty) {
        _error = 'Casting failed';
        _errorSeq++;
      }
      if (status.state == CastConnectionState.idle) {
        _mediaStatus = null;
      }
    }
    _notify();
  }

  void _onMediaStatus(CastMediaStatus status) {
    if (_disposed) return;
    _mediaStatus = status;
    _notify();
  }

  void _reportError(String message) {
    if (_disposed) return;
    _error = message;
    _errorSeq++;
    _notify();
  }

  void _notify() {
    if (_disposed) return;
    notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    for (final subscription in _subscriptions) {
      unawaited(subscription.cancel());
    }
    _subscriptions.clear();
    super.dispose();
  }
}

/// The channel-backed platform, owned for the app lifetime.
final castPlatformProvider = Provider<CastPlatform>((ref) {
  final platform = ChannelCastPlatform();
  ref.onDispose(platform.dispose);
  return platform;
});

/// The app-level Cast service. Instantiating it starts the availability
/// probe; the service is never tied to a route.
final castServiceProvider = Provider<CastService>((ref) {
  final service = CastService(ref.watch(castPlatformProvider));
  ref.onDispose(service.dispose);
  unawaited(service.init());
  return service;
});

final castControllerProvider = NotifierProvider<CastController, CastState>(
  CastController.new,
);

/// Riverpod facade over [CastService].
class CastController extends Notifier<CastState> {
  @override
  CastState build() {
    final service = ref.watch(castServiceProvider);
    void onChange() {
      if (ref.mounted) state = service.state;
    }

    service.addListener(onChange);
    ref.onDispose(() => service.removeListener(onChange));
    return service.state;
  }

  CastService get _service => ref.read(castServiceProvider);

  Future<void> startDiscovery() => _service.startDiscovery();
  Future<void> stopDiscovery() => _service.stopDiscovery();
  Future<void> selectDevice(CastDevice device) => _service.selectDevice(device);
  Future<void> disconnect() => _service.disconnect();
  void setMedia(CastMediaRequest? media) => _service.setMedia(media);
}
