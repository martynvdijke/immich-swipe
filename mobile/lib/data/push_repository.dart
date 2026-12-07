import 'package:dio/dio.dart';

import '../core/api_client.dart';
import '../models/push_config.dart';

/// Push endpoints of the immich-swipe backend. Uses the same Dio client as
/// every other repository, so the session token is attached automatically.
class PushRepository {
  PushRepository(this._dio);
  final Dio _dio;

  Future<PushConfig> getConfig() async {
    try {
      final r = await _dio.get('/push/config');
      return PushConfig.fromJson(r.data as Map<String, dynamic>);
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<void> registerDevice({
    required String token,
    required String platform,
    required String deviceName,
    required String appVersion,
  }) async {
    try {
      await _dio.post(
        '/push/devices',
        data: {
          'token': token,
          'platform': platform,
          'device_name': deviceName,
          'app_version': appVersion,
        },
      );
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<void> unregisterDevice(String token) async {
    try {
      await _dio.delete('/push/devices', data: {'token': token});
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }
}
