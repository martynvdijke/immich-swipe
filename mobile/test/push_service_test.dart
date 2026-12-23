import 'dart:async';

import 'package:dio/dio.dart';
import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:immich_swipe/core/push_service.dart';
import 'package:immich_swipe/core/secure_store.dart';
import 'package:immich_swipe/data/push_repository.dart';
import 'package:immich_swipe/models/push_config.dart';

const _usableConfig = PushConfig(
  enabled: true,
  apiKey: 'api-key',
  appId: 'app-id',
  messagingSenderId: 'sender-id',
  projectId: 'project-id',
);

class _FakeStore extends SecureStore {
  _FakeStore(this.value);

  bool? value;
  int reads = 0;
  final writes = <bool>[];

  @override
  Future<bool?> readNotificationsEnabled() async {
    reads++;
    return value;
  }

  @override
  Future<bool> readNotificationsEnabledBool() async => value ?? false;

  @override
  Future<void> writeNotificationsEnabled(bool v) async {
    writes.add(v);
    value = v;
  }
}

class _FakePushRepository extends PushRepository {
  _FakePushRepository() : super(Dio());

  PushConfig? config = _usableConfig;
  int configCalls = 0;
  final registrations = <String>[];
  final unregistrations = <String>[];
  bool registerSucceeds = true;

  @override
  Future<PushConfig> getConfig() async {
    configCalls++;
    final current = config;
    if (current == null) throw Exception('no push config');
    return current;
  }

  @override
  Future<void> registerDevice({
    required String token,
    required String platform,
    required String deviceName,
    required String appVersion,
  }) async {
    if (!registerSucceeds) throw Exception('register failed');
    registrations.add(token);
  }

  @override
  Future<void> unregisterDevice(String token) async {
    unregistrations.add(token);
  }
}

class _FakePlatform implements PushPlatform {
  bool ready = false;
  int initializeCalls = 0;
  int permissionCalls = 0;
  int getTokenCalls = 0;
  int deleteTokenCalls = 0;
  AuthorizationStatus permission = AuthorizationStatus.authorized;
  String? token = 'token-1';
  Completer<void>? initializeGate;

  final _message = StreamController<RemoteMessage>.broadcast();
  final _opened = StreamController<RemoteMessage>.broadcast();
  final _refresh = StreamController<String>.broadcast();

  @override
  bool get isReady => ready;

  @override
  Stream<RemoteMessage> get onMessage => _message.stream;

  @override
  Stream<RemoteMessage> get onMessageOpenedApp => _opened.stream;

  @override
  Stream<String> get onTokenRefresh => _refresh.stream;

  @override
  Future<void> initialize(PushConfig config) async {
    initializeCalls++;
    final gate = initializeGate;
    if (gate != null) await gate.future;
    ready = true;
  }

  @override
  Future<AuthorizationStatus> requestPermission() async {
    permissionCalls++;
    return permission;
  }

  @override
  Future<String?> getToken() async {
    getTokenCalls++;
    return token;
  }

  @override
  Future<void> deleteToken() async {
    deleteTokenCalls++;
    token = null;
  }

  Future<void> close() async {
    await _message.close();
    await _opened.close();
    await _refresh.close();
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  group('SecureStore notification choice', () {
    test('is null when the user has never chosen', () async {
      FlutterSecureStorage.setMockInitialValues({});
      final store = SecureStore();
      expect(await store.readNotificationsEnabled(), isNull);
      expect(await store.readNotificationsEnabledBool(), isFalse);
    });

    test(
      'returns true for an explicit opt-in and false for an opt-out',
      () async {
        FlutterSecureStorage.setMockInitialValues({
          'notificationsEnabled': 'true',
        });
        expect(await SecureStore().readNotificationsEnabled(), isTrue);

        FlutterSecureStorage.setMockInitialValues({
          'notificationsEnabled': 'false',
        });
        expect(await SecureStore().readNotificationsEnabled(), isFalse);
      },
    );
  });

  group('PushService tri-state auto-enable', () {
    late _FakeStore store;
    late _FakePushRepository repository;
    late _FakePlatform platform;
    late PushService service;

    setUp(() {
      store = _FakeStore(null);
      repository = _FakePushRepository();
      platform = _FakePlatform();
      service = PushService(repository, store, platform: platform);
    });

    tearDown(() async {
      service.dispose();
      await platform.close();
    });

    test(
      'explicit opt-out returns false without prompting or fetching config',
      () async {
        store.value = false;
        platform.ready = true;

        expect(await service.ensureEnabled(), isFalse);

        expect(repository.configCalls, 0);
        expect(platform.initializeCalls, 0);
        expect(platform.permissionCalls, 0);
        expect(platform.getTokenCalls, 0);
        expect(repository.registrations, isEmpty);
        expect(store.writes, isEmpty);
        expect(store.value, isFalse);
      },
    );

    test(
      'explicit opt-in restores Firebase via prepare without prompting',
      () async {
        store.value = true;
        platform.ready = true;
        platform.token = 'existing-token';

        expect(await service.ensureEnabled(), isTrue);
        await pumpEventQueue();

        expect(platform.initializeCalls, 0);
        expect(platform.permissionCalls, 0);
        expect(repository.registrations, ['existing-token']);
        expect(store.writes, isEmpty);
        expect(store.value, isTrue);
      },
    );

    test('unset choice with denied permission persists an opt-out', () async {
      store.value = null;
      platform.permission = AuthorizationStatus.denied;

      expect(await service.ensureEnabled(), isFalse);

      expect(platform.initializeCalls, 1);
      expect(platform.permissionCalls, 1);
      expect(platform.getTokenCalls, 0);
      expect(repository.registrations, isEmpty);
      expect(store.writes, [false]);
      expect(store.value, isFalse);
    });

    test(
      'unset choice with granted permission registers and opts in',
      () async {
        store.value = null;
        platform.permission = AuthorizationStatus.authorized;
        platform.token = 'new-token';

        expect(await service.ensureEnabled(), isTrue);

        expect(repository.configCalls, 1);
        expect(platform.initializeCalls, 1);
        expect(platform.permissionCalls, 1);
        expect(repository.registrations, ['new-token']);
        expect(store.writes, [true]);
        expect(store.value, isTrue);
      },
    );

    test('unset choice without a usable server config stays unset', () async {
      store.value = null;
      repository.config = null;

      expect(await service.ensureEnabled(), isFalse);

      expect(repository.configCalls, 1);
      expect(platform.initializeCalls, 0);
      expect(platform.permissionCalls, 0);
      expect(store.writes, isEmpty);
      expect(store.value, isNull);
    });

    test('concurrent ensureEnabled calls share one attempt', () async {
      store.value = null;
      platform.initializeGate = Completer<void>();

      final first = service.ensureEnabled();
      final second = service.ensureEnabled();
      expect(identical(first, second), isTrue);

      platform.initializeGate!.complete();
      final results = await Future.wait([first, second]);

      expect(results, [isTrue, isTrue]);
      expect(platform.initializeCalls, 1);
      expect(platform.permissionCalls, 1);
      expect(repository.registrations, ['token-1']);
      expect(store.writes, [true]);
    });

    test(
      'disable is an explicit opt-out that unregisters and deletes token',
      () async {
        store.value = true;
        platform.ready = true;
        platform.token = 'token-on';

        await service.disable();

        expect(repository.unregistrations, ['token-on']);
        expect(platform.deleteTokenCalls, 1);
        expect(store.writes, [false]);
        expect(store.value, isFalse);
      },
    );

    test('logout unregister keeps the stored choice', () async {
      store.value = true;
      platform.ready = true;
      platform.token = 'token-logout';

      await service.unregister();

      expect(repository.unregistrations, ['token-logout']);
      expect(platform.deleteTokenCalls, 0);
      expect(store.writes, isEmpty);
      expect(store.value, isTrue);
    });
  });
}
