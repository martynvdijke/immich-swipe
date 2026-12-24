// ignore_for_file: deprecated_member_use
import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:immich_swipe/core/api_client.dart';
import 'package:immich_swipe/core/device_pairing.dart';
import 'package:immich_swipe/core/secure_store.dart';
import 'package:immich_swipe/features/auth/login_screen.dart';
import 'package:immich_swipe/state/providers.dart';

class _FakeSecureStore extends SecureStore {
  final Map<String, String> saved = {};

  @override
  Future<Map<String, String?>> readSession() async => {};

  @override
  Future<void> saveSession({
    required String serverUrl,
    required String token,
    required String userName,
    required String mode,
  }) async {
    saved['serverUrl'] = serverUrl;
    saved['token'] = token;
    saved['userName'] = userName;
    saved['mode'] = mode;
  }

  @override
  Future<void> clearSession() async {}

  @override
  Future<Set<String>> readReviewed(String a, String b) async => {};

  @override
  Future<void> writeReviewed(String a, String b, Set<String> ids) async {}

  @override
  Future<void> addReviewed(String a, String b, String id) async {}
}

Dio _stubDio(Future<Response<dynamic>> Function(RequestOptions) handler) {
  final dio = Dio(BaseOptions(baseUrl: 'http://example.com'));
  dio.interceptors.add(
    InterceptorsWrapper(
      onRequest: (options, h) async {
        try {
          h.resolve(await handler(options));
        } on DioException catch (e) {
          h.reject(e);
        }
      },
    ),
  );
  return dio;
}

DioException _httpError(
  RequestOptions options,
  int status,
  Map<String, dynamic> data, {
  Map<String, List<String>>? headers,
}) {
  return DioException(
    requestOptions: options,
    type: DioExceptionType.badResponse,
    response: Response<dynamic>(
      requestOptions: options,
      statusCode: status,
      data: data,
      headers: headers == null ? null : Headers.fromMap(headers),
    ),
  );
}

void main() {
  test('pairing helpers format codes and normalize server URLs', () {
    expect(formatPairingCode('k7m4qx'), 'K7M-4QX');
    expect(formatPairingCode('K7M4QX'), 'K7M-4QX');
    expect(
      normalizePairingServerUrl(' https://swipe.example.com/// '),
      'https://swipe.example.com',
    );
  });

  test(
    'DevicePairingClient.start parses 6-character pairing response',
    () async {
      RequestOptions? seen;
      final client = DevicePairingClient(
        serverUrl: 'https://swipe.example.com/',
        dio: _stubDio((o) async {
          seen = o;
          return Response<dynamic>(
            requestOptions: o,
            statusCode: 200,
            data: {
              'device_code': 'device-code-123',
              'user_code': 'K7M4QX',
              'verification_uri': 'https://swipe.example.com/auth/device',
              'verification_uri_complete':
                  'https://swipe.example.com/auth/device?code=K7M4QX',
              'expires_in': 600,
              'interval': 2,
            },
          );
        }),
      );
      final start = await client.start(deviceName: 'Living Room TV');
      expect(seen?.path, '/auth/device/start');
      expect(seen?.data, {'device_name': 'Living Room TV'});
      expect(start.userCode, 'K7M4QX');
      expect(start.deviceCode, 'device-code-123');
      expect(start.verificationUriComplete, contains('?code=K7M4QX'));
      expect(start.expiresIn, 600);
      expect(start.interval, 2);
    },
  );

  test('DevicePairingClient.start rejects incomplete responses', () async {
    final client = DevicePairingClient(
      serverUrl: 'https://swipe.example.com',
      dio: _stubDio(
        (o) async => Response<dynamic>(
          requestOptions: o,
          statusCode: 200,
          data: {'device_code': 'x', 'user_code': 'BAD'},
        ),
      ),
    );
    await expectLater(
      client.start(),
      throwsA(
        isA<AppException>().having((e) => e.code, 'code', 'invalid_response'),
      ),
    );
  });

  test(
    'DevicePairingClient.poll maps pending, slow_down and failures',
    () async {
      final pending = await _capturePoll(
        (o) async => throw _httpError(
          o,
          400,
          {'error': 'authorization_pending', 'error_description': 'pending'},
          headers: {
            'retry-after': ['2'],
          },
        ),
      );
      expect(pending, isA<PairingPending>());
      expect((pending as PairingPending).retryAfterSeconds, 2);

      final slow = await _capturePoll(
        (o) async => throw _httpError(
          o,
          400,
          {'error': 'slow_down'},
          headers: {
            'retry-after': ['5'],
          },
        ),
      );
      expect(slow, isA<PairingSlowDown>());
      expect((slow as PairingSlowDown).retryAfterSeconds, 5);

      final denied = await _capturePoll(
        (o) async => throw _httpError(o, 400, {
          'error': 'access_denied',
          'error_description': 'denied',
        }),
      );
      expect(denied, isA<PairingFailed>());
      expect((denied as PairingFailed).code, 'access_denied');

      final expired = await _capturePoll(
        (o) async => throw _httpError(o, 400, {'error': 'expired_token'}),
      );
      expect((expired as PairingFailed).code, 'expired_token');

      final invalid = await _capturePoll(
        (o) async => throw _httpError(o, 400, {'error': 'invalid_grant'}),
      );
      expect((invalid as PairingFailed).code, 'invalid_grant');
    },
  );

  test('DevicePairingClient.poll returns approved session payload', () async {
    final client = DevicePairingClient(
      serverUrl: 'https://swipe.example.com',
      dio: _stubDio(
        (o) async => Response<dynamic>(
          requestOptions: o,
          statusCode: 200,
          data: {
            'token': 'fresh-session-token',
            'token_type': 'Bearer',
            'userName': 'Alice',
            'mode': 'apiKey',
            'hasApiKey': true,
            'user': {
              'id': 'u1',
              'name': 'Alice',
              'username': 'Alice',
              'email': 'alice@example.com',
            },
          },
        ),
      ),
    );
    final result = await client.poll('device-code');
    expect(result, isA<PairingApproved>());
    final approved = result as PairingApproved;
    expect(approved.token, 'fresh-session-token');
    expect(approved.userName, 'Alice');
    expect(approved.mode, 'apiKey');
    expect(approved.hasApiKey, true);
    expect(approved.email, 'alice@example.com');
    expect(approved.userId, 'u1');
  });

  test(
    'completeDevicePairing saves token through existing session state',
    () async {
      final store = _FakeSecureStore();
      final container = ProviderContainer(
        overrides: [secureStoreProvider.overrideWithValue(store)],
      );
      addTearDown(container.dispose);
      await container
          .read(sessionProvider.notifier)
          .completeDevicePairing(
            serverUrl: 'https://swipe.example.com',
            approved: const PairingApproved(
              token: 'paired-token',
              userName: 'Alice',
              mode: 'apiKey',
              hasApiKey: true,
            ),
          );
      final state = container.read(sessionProvider);
      expect(state.session?.token, 'paired-token');
      expect(state.session?.userName, 'Alice');
      expect(state.session?.serverUrl, 'https://swipe.example.com');
      expect(state.session?.mode, 'apiKey');
      expect(store.saved['token'], 'paired-token');
      expect(store.saved['serverUrl'], 'https://swipe.example.com');
    },
  );

  testWidgets('LoginScreen pairing card displays code and actions', (
    tester,
  ) async {
    final oldOnError = FlutterError.onError;
    FlutterError.onError = (d) {
      if (!d.toString().contains('overflowed')) oldOnError?.call(d);
    };
    addTearDown(() => FlutterError.onError = oldOnError);

    Dio pairingDio() => _stubDio((o) async {
      if (o.path == '/auth/device/start') {
        return Response<dynamic>(
          requestOptions: o,
          statusCode: 200,
          data: {
            'device_code': 'device-code',
            'user_code': 'K7M4QX',
            'verification_uri': 'https://swipe.example.com/auth/device',
            'verification_uri_complete':
                'https://swipe.example.com/auth/device?code=K7M4QX',
            'expires_in': 600,
            'interval': 2,
          },
        );
      }
      if (o.path == '/auth/device/poll') {
        throw _httpError(
          o,
          400,
          {'error': 'authorization_pending'},
          headers: {
            'retry-after': ['2'],
          },
        );
      }
      return Response<dynamic>(
        requestOptions: o,
        statusCode: 200,
        data: {'oauthEnabled': false, 'oauthButtonText': 'SSO'},
      );
    });

    final container = ProviderContainer(
      overrides: [
        authDioFactoryProvider.overrideWithValue((_, _) => pairingDio()),
        devicePairingDioFactoryProvider.overrideWithValue((_) => pairingDio()),
        secureStoreProvider.overrideWithValue(_FakeSecureStore()),
      ],
    );
    addTearDown(container.dispose);

    await tester.pumpWidget(
      UncontrolledProviderScope(
        container: container,
        child: const MaterialApp(home: LoginScreen()),
      ),
    );
    await tester.pump();

    await tester.enterText(
      find.widgetWithText(TextField, 'Server URL'),
      'https://swipe.example.com',
    );
    await tester.pump();
    final pairingButton = find.text('Sign in with code');
    await tester.ensureVisible(pairingButton);
    await tester.pump();
    await tester.tap(pairingButton);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 20));
    await tester.pump();

    expect(find.text('K7M-4QX'), findsOneWidget);
    expect(
      find.textContaining('open https://swipe.example.com/auth/device'),
      findsOneWidget,
    );
    expect(find.text('Open browser'), findsOneWidget);
    expect(find.text('Copy code'), findsOneWidget);
    expect(find.text('Cancel'), findsOneWidget);

    // Dispose the screen so its polling timer is cancelled before teardown.
    await tester.pumpWidget(const SizedBox());
    await tester.pump();
  });
}

Future<PairingPollResult> _capturePoll(
  Future<Response<dynamic>> Function(RequestOptions) handler,
) {
  final client = DevicePairingClient(
    serverUrl: 'https://swipe.example.com',
    dio: _stubDio(handler),
  );
  return client.poll('device-code');
}
