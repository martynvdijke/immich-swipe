import 'package:dio/dio.dart';

import 'api_client.dart';

/// Client for the backend's six-character Device Pairing v1 endpoints.
///
/// This client talks to the swipe backend root (`<serverUrl>/auth/device/...`),
/// not the `/api` proxy base used by the rest of the app.
class DevicePairingClient {
  DevicePairingClient({required String serverUrl, Dio? dio})
    : _dio =
          dio ??
          Dio(
            BaseOptions(
              baseUrl: normalizePairingServerUrl(serverUrl),
              connectTimeout: const Duration(seconds: 15),
              receiveTimeout: const Duration(seconds: 30),
              headers: {'Accept': 'application/json'},
            ),
          );

  final Dio _dio;

  Future<PairingStart> start({String? deviceName}) async {
    try {
      final r = await _dio.post<dynamic>(
        '/auth/device/start',
        data: <String, dynamic>{
          if (deviceName != null && deviceName.trim().isNotEmpty)
            'device_name': deviceName.trim(),
        },
      );
      final data = r.data;
      if (data is! Map) {
        throw const FormatException(
          'Server returned an invalid pairing response',
        );
      }
      return PairingStart.fromJson(Map<String, dynamic>.from(data));
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    } on FormatException catch (e) {
      throw AppException('invalid_response', e.message);
    }
  }

  Future<PairingPollResult> poll(String deviceCode) async {
    try {
      final r = await _dio.post<dynamic>(
        '/auth/device/poll',
        data: <String, dynamic>{'device_code': deviceCode},
      );
      final data = r.data;
      if (data is! Map) {
        throw const FormatException(
          'Server returned an invalid pairing response',
        );
      }
      return PairingApproved.fromJson(Map<String, dynamic>.from(data));
    } on DioException catch (e) {
      final response = e.response;
      final data = response?.data;
      if (data is Map) {
        final map = Map<String, dynamic>.from(data);
        final code = (map['error'] ?? map['code'] ?? '').toString();
        final description = (map['error_description'] ?? map['message'] ?? code)
            .toString();
        switch (code) {
          case 'authorization_pending':
            return PairingPending(retryAfterSeconds: _retryAfter(response, 2));
          case 'slow_down':
            return PairingSlowDown(retryAfterSeconds: _retryAfter(response, 5));
          case 'access_denied':
          case 'expired_token':
          case 'invalid_grant':
          case 'invalid_request':
            return PairingFailed(
              code: code,
              message: description.isEmpty ? code : description,
              statusCode: response?.statusCode,
            );
        }
      }
      // Network failures/5xx are transient: callers retry with backoff.
      throw ApiClient.mapError(e);
    } on FormatException catch (e) {
      throw AppException('invalid_response', e.message);
    }
  }

  static int _retryAfter(Response<dynamic>? response, int fallback) {
    final raw = response?.headers.value('retry-after');
    final parsed = int.tryParse((raw ?? '').trim());
    if (parsed != null && parsed > 0) return parsed;
    return fallback;
  }
}

String normalizePairingServerUrl(String url) =>
    url.trim().replaceAll(RegExp(r'/+$'), '');

String formatPairingCode(String code) {
  final c = code.trim().toUpperCase();
  if (c.length == 6) return '${c.substring(0, 3)}-${c.substring(3)}';
  return c;
}

class PairingStart {
  const PairingStart({
    required this.deviceCode,
    required this.userCode,
    required this.verificationUri,
    required this.verificationUriComplete,
    required this.expiresIn,
    required this.interval,
  });

  final String deviceCode;
  final String userCode;
  final String verificationUri;
  final String verificationUriComplete;
  final int expiresIn;
  final int interval;

  factory PairingStart.fromJson(Map<String, dynamic> json) {
    final deviceCode = (json['device_code'] ?? '').toString().trim();
    final userCode = (json['user_code'] ?? '').toString().trim();
    final verificationUri = (json['verification_uri'] ?? '').toString().trim();
    final verificationComplete = (json['verification_uri_complete'] ?? '')
        .toString()
        .trim();
    if (deviceCode.isEmpty ||
        userCode.length != 6 ||
        verificationUri.isEmpty ||
        Uri.tryParse(verificationUri) == null) {
      throw const FormatException(
        'Server returned an incomplete pairing response',
      );
    }
    final expiresRaw = json['expires_in'];
    final intervalRaw = json['interval'];
    return PairingStart(
      deviceCode: deviceCode,
      userCode: userCode.toUpperCase(),
      verificationUri: verificationUri,
      verificationUriComplete: verificationComplete.isEmpty
          ? verificationUri
          : verificationComplete,
      expiresIn: expiresRaw is num ? expiresRaw.toInt() : 600,
      interval: intervalRaw is num ? intervalRaw.toInt() : 2,
    );
  }
}

sealed class PairingPollResult {
  const PairingPollResult();
}

class PairingPending extends PairingPollResult {
  const PairingPending({this.retryAfterSeconds = 2});
  final int retryAfterSeconds;
}

class PairingSlowDown extends PairingPollResult {
  const PairingSlowDown({this.retryAfterSeconds = 5});
  final int retryAfterSeconds;
}

class PairingFailed extends PairingPollResult {
  const PairingFailed({
    required this.code,
    required this.message,
    this.statusCode,
  });
  final String code;
  final String message;
  final int? statusCode;
}

class PairingApproved extends PairingPollResult {
  const PairingApproved({
    required this.token,
    required this.userName,
    this.mode = 'apiKey',
    this.hasApiKey = true,
    this.email = '',
    this.userId = '',
  });

  final String token;
  final String userName;
  final String mode;
  final bool hasApiKey;
  final String email;
  final String userId;

  factory PairingApproved.fromJson(Map<String, dynamic> json) {
    final token = (json['token'] ?? '').toString().trim();
    if (token.isEmpty) {
      throw const FormatException('Server returned no session token');
    }
    final user = json['user'] is Map
        ? Map<String, dynamic>.from(json['user'] as Map)
        : const <String, dynamic>{};
    var userName = (json['userName'] ?? '').toString().trim();
    if (userName.isEmpty) {
      userName = (user['username'] ?? user['name'] ?? '').toString().trim();
    }
    if (userName.isEmpty) {
      throw const FormatException('Server returned no user name');
    }
    final mode = (json['mode'] ?? '').toString().trim().isEmpty
        ? 'apiKey'
        : (json['mode'] ?? '').toString().trim();
    return PairingApproved(
      token: token,
      userName: userName,
      mode: mode,
      hasApiKey: json['hasApiKey'] is bool
          ? json['hasApiKey'] as bool
          : mode != 'accessToken',
      email: (user['email'] ?? '').toString(),
      userId: (user['id'] ?? '').toString(),
    );
  }
}
