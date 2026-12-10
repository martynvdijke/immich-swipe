import 'package:dio/dio.dart';
import '../core/api_client.dart';
import '../models/session.dart';

class AuthRepository {
  AuthRepository(this._dio);
  final Dio _dio;

  Future<AuthConfig> getConfig() async {
    try {
      final r = await _dio.get('/auth/config');
      return AuthConfig.fromJson(r.data as Map<String, dynamic>);
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  /// Cheap authenticated probe (`GET /auth/session`) used to validate a
  /// restored token without touching Immich. Throws [AppException] with the
  /// backend status (401 = session gone, 428 = API key required).
  Future<void> sessionInfo() async {
    try {
      await _dio.get('/auth/session');
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<LoginResult> login({
    required String userName,
    required String password,
  }) async {
    try {
      final r = await _dio.post('/auth/login', data: {
        'userName': userName,
        'password': password,
      });
      return LoginResult.fromJson(r.data as Map<String, dynamic>);
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<LoginResult> createAccount({
    required String userName,
    required String password,
    String? apiKey,
  }) async {
    try {
      final r = await _dio.post('/auth/login', data: {
        'userName': userName,
        'password': password,
        'create': true,
        if (apiKey != null && apiKey.isNotEmpty) 'apiKey': apiKey,
      });
      return LoginResult.fromJson(r.data as Map<String, dynamic>);
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<void> setApiKey(String apiKey) async {
    try {
      await _dio.post('/auth/account/apikey', data: {'apiKey': apiKey});
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  /// Starts the SSO handoff. The `client: mobile` flag makes the backend
  /// redirect to the standalone `/oauth/mobile` page (which does not consume the
  /// one-time code) instead of the web app's `/login` SPA route.
  Future<Map<String, dynamic>> oauthStart({String client = 'mobile'}) async {
    try {
      final r = await _dio.post('/auth/oauth/start', data: <String, dynamic>{'client': client});
      return r.data as Map<String, dynamic>;
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<LoginResult> oauthFinish(String code) async {
    try {
      final r = await _dio.post('/auth/oauth/finish', data: {'code': code});
      return LoginResult.fromJson(r.data as Map<String, dynamic>);
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  /// Deletes the app-local account and every swipe session for it. The backend
  /// requires the caller to type their user name as an explicit confirmation.
  Future<void> deleteAccount({required String confirm}) async {
    try {
      await _dio.delete('/auth/account', data: {'confirm': confirm});
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }

  Future<void> logout() async {
    try {
      await _dio.post('/auth/logout');
    } on DioException catch (e) {
      throw ApiClient.mapError(e);
    }
  }
}
