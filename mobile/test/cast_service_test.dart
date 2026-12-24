import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:immich_swipe/core/cast/cast_models.dart';
import 'package:immich_swipe/core/cast/cast_service.dart';

const StandardMethodCodec _codec = StandardMethodCodec();
const Object _fallback = Object();

/// Installs fake platform handlers for the Cast method and event channels using
/// [TestDefaultBinaryMessenger].
class _CastChannels {
  _CastChannels({this.available = true}) {
    _install();
  }

  final TestDefaultBinaryMessenger _messenger =
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
  final List<MethodCall> calls = [];
  final List<Map<String, Object?>> loadRequests = [];
  bool available;
  Future<Object?> Function(MethodCall call)? onCall;

  MethodCall? callNamed(String name) {
    for (final call in calls.reversed) {
      if (call.method == name) return call;
    }
    return null;
  }

  List<MethodCall> callsNamed(String name) =>
      calls.where((call) => call.method == name).toList();

  void _install() {
    _messenger.setMockMethodCallHandler(
      const MethodChannel(castMethodChannelName),
      (call) async {
        calls.add(call);
        if (call.method == 'loadMedia') {
          loadRequests.add(Map<String, Object?>.from(call.arguments as Map));
        }
        final custom = onCall;
        if (custom != null) {
          final result = await custom(call);
          if (!identical(result, _fallback)) return result;
        }
        if (call.method == 'isAvailable') return available;
        return null;
      },
    );
    for (final name in [
      castDevicesChannelName,
      castStateChannelName,
      castMediaStatusChannelName,
    ]) {
      _messenger.setMockMethodCallHandler(
        MethodChannel(name),
        (_) async => null,
      );
    }
  }

  /// Emits an event on [channel] as if the platform sent it.
  Future<void> emit(String channel, Object? event) async {
    await _messenger.handlePlatformMessage(
      channel,
      _codec.encodeSuccessEnvelope(event),
      (_) {},
    );
    await pumpEvents();
  }

  Future<void> dispose() async {
    _messenger.setMockMethodCallHandler(
      const MethodChannel(castMethodChannelName),
      null,
    );
    for (final name in [
      castDevicesChannelName,
      castStateChannelName,
      castMediaStatusChannelName,
    ]) {
      _messenger.setMockMethodCallHandler(MethodChannel(name), null);
    }
  }
}

Future<void> pumpEvents() async {
  for (var i = 0; i < 6; i++) {
    await Future<void>.delayed(Duration.zero);
  }
}

CastMediaRequest _media(String name) => CastMediaRequest(
  url: 'https://swipe.test/cast/media/$name.jpg',
  contentType: 'image/jpeg',
  title: name,
  subtitle: '2026-08-01',
);

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  late _CastChannels channels;
  late CastService service;

  tearDown(() async {
    service.dispose();
    await channels.dispose();
  });

  test('unavailable platform stays silent and ignores actions', () async {
    channels = _CastChannels(available: false);
    service = CastService(ChannelCastPlatform());
    await service.init();

    expect(service.state.available, isFalse);
    expect(service.state.initialized, isTrue);

    await service.startDiscovery();
    await service.selectDevice(const CastDevice(id: 'r1', name: 'TV'));
    service.setMedia(_media('a'));
    await service.disconnect();

    expect(channels.calls.map((c) => c.method), ['isAvailable']);
    expect(service.state.error, isEmpty);
    expect(service.state.devices, isEmpty);
  });

  test('discovers devices from the devices event channel', () async {
    channels = _CastChannels();
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    await service.startDiscovery();
    expect(channels.callNamed('startDiscovery'), isNotNull);

    await channels.emit(castDevicesChannelName, [
      {'id': 'route-1', 'name': 'Living Room TV'},
      {'id': '', 'name': 'Ignored'},
    ]);

    expect(service.state.devices, const [
      CastDevice(id: 'route-1', name: 'Living Room TV'),
    ]);
  });

  test('loads current item on connect and reloads on item change', () async {
    channels = _CastChannels();
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    service.setMedia(_media('first'));
    await pumpEvents();
    expect(channels.loadRequests, isEmpty);

    await service.selectDevice(
      const CastDevice(id: 'route-1', name: 'Living Room TV'),
    );
    expect(channels.callNamed('selectDevice')?.arguments, {
      'deviceId': 'route-1',
    });
    expect(service.state.session.state, CastConnectionState.connecting);

    await channels.emit(castStateChannelName, {
      'state': 'connected',
      'deviceName': 'Living Room TV',
      'error': '',
    });

    expect(service.state.session.state, CastConnectionState.connected);
    expect(service.state.session.deviceName, 'Living Room TV');
    expect(channels.loadRequests, hasLength(1));
    expect(channels.loadRequests.single, {
      'url': 'https://swipe.test/cast/media/first.jpg',
      'contentType': 'image/jpeg',
      'title': 'first',
      'subtitle': '2026-08-01',
      'isVideo': false,
    });

    service.setMedia(_media('second'));
    await pumpEvents();
    expect(channels.loadRequests, hasLength(2));
    expect(channels.loadRequests.last['url'], contains('second.jpg'));

    // Re-setting the same item does not trigger another load.
    service.setMedia(_media('second'));
    await pumpEvents();
    expect(channels.loadRequests, hasLength(2));
  });

  test('loads the latest item when it changes while connecting', () async {
    channels = _CastChannels();
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    service.setMedia(_media('old'));
    await service.selectDevice(const CastDevice(id: 'route-1', name: 'TV'));
    service.setMedia(_media('new'));
    await pumpEvents();
    expect(channels.loadRequests, isEmpty);

    await channels.emit(castStateChannelName, {
      'state': 'connected',
      'deviceName': 'TV',
      'error': '',
    });

    expect(channels.loadRequests, hasLength(1));
    expect(channels.loadRequests.single['url'], contains('new.jpg'));
  });

  test('disconnect stops casting and ignores later media changes', () async {
    channels = _CastChannels();
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    service.setMedia(_media('first'));
    await service.selectDevice(const CastDevice(id: 'r1', name: 'TV'));
    await channels.emit(castStateChannelName, {
      'state': 'connected',
      'deviceName': 'TV',
    });
    expect(channels.loadRequests, hasLength(1));

    await service.disconnect();
    expect(channels.callNamed('disconnect'), isNotNull);
    expect(service.state.session.state, CastConnectionState.idle);

    service.setMedia(_media('second'));
    await pumpEvents();
    expect(channels.loadRequests, hasLength(1));
  });

  test('stale load failures are suppressed after the item changes', () async {
    final loads = <String, Completer<Object?>>{};
    channels = _CastChannels()
      ..onCall = (call) async {
        if (call.method == 'loadMedia') {
          final url = (call.arguments as Map)['url'] as String;
          final completer = Completer<Object?>();
          loads[url] = completer;
          return completer.future;
        }
        return _fallback;
      };
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    service.setMedia(_media('first'));
    await service.selectDevice(const CastDevice(id: 'r1', name: 'TV'));
    await channels.emit(castStateChannelName, {
      'state': 'connected',
      'deviceName': 'TV',
    });
    await pumpEvents();
    expect(loads.keys, hasLength(1));
    expect(loads.keys.single, contains('first.jpg'));

    service.setMedia(_media('second'));
    await pumpEvents();
    expect(loads.keys, hasLength(2));

    // The first item's load fails late; it must not surface as an error.
    loads[loads.keys.first]!.completeError(
      PlatformException(code: 'load_failed'),
    );
    await pumpEvents();
    expect(service.state.error, isEmpty);
    expect(service.state.errorSeq, 0);

    // The current item's failure does surface once.
    loads[loads.keys.last]!.completeError(
      PlatformException(code: 'load_failed'),
    );
    await pumpEvents();
    expect(service.state.error, 'Could not cast this item');
    expect(service.state.errorSeq, 1);
  });

  test('surfaces session failure and media status events', () async {
    channels = _CastChannels();
    service = CastService(ChannelCastPlatform());
    await service.init();
    await pumpEvents();

    await channels.emit(castStateChannelName, {
      'state': 'failed',
      'deviceName': '',
      'error': 'Could not start casting session (code 7)',
    });

    expect(service.state.session.state, CastConnectionState.failed);
    expect(service.state.error, 'Could not start casting session (code 7)');
    expect(service.state.errorSeq, 1);

    await channels.emit(castMediaStatusChannelName, {
      'playerState': 'playing',
      'isPlaying': true,
      'currentTime': 12.5,
      'duration': 60,
    });

    expect(service.state.mediaStatus?.playerState, 'playing');
    expect(service.state.mediaStatus?.isPlaying, isTrue);
    expect(service.state.mediaStatus?.currentTime, 12.5);
  });
}
