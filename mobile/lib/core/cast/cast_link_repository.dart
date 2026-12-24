import 'package:dio/dio.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../state/providers.dart';

/// A short-lived public capability URL issued by the swipe backend for one
/// review asset. The Chromecast fetches it directly; no Immich key is exposed.
class CastLink {
  const CastLink({
    required this.url,
    required this.contentType,
    this.title = '',
    this.isVideo = false,
    this.expiresAt = '',
  });

  final String url;
  final String contentType;
  final String title;
  final bool isVideo;
  final String expiresAt;

  factory CastLink.fromJson(Map<String, dynamic> json) {
    return CastLink(
      url: json['url']?.toString() ?? '',
      contentType: json['contentType']?.toString() ?? '',
      title: json['title']?.toString() ?? '',
      isVideo: json['isVideo'] == true,
      expiresAt: json['expiresAt']?.toString() ?? '',
    );
  }
}

/// Requests a cast media link for the current swipe account/asset.
abstract class CastLinkRepository {
  Future<CastLink> createLink({required String assetId, required String kind});
}

class HttpCastLinkRepository implements CastLinkRepository {
  HttpCastLinkRepository(this._dio);
  final Dio _dio;

  @override
  Future<CastLink> createLink({
    required String assetId,
    required String kind,
  }) async {
    try {
      final response = await _dio.post<Map<String, dynamic>>(
        '/cast/media-links',
        data: {'assetId': assetId, 'kind': kind},
      );
      final data = response.data;
      if (data == null) {
        throw const FormatException('empty cast link response');
      }
      final link = CastLink.fromJson(data);
      if (link.url.isEmpty || link.contentType.isEmpty) {
        throw const FormatException('incomplete cast link response');
      }
      return link;
    } on DioException catch (e) {
      throw ApiClientException.fromDio(e);
    }
  }
}

class ApiClientException implements Exception {
  ApiClientException(this.message, {this.statusCode});
  final String message;
  final int? statusCode;

  factory ApiClientException.fromDio(DioException e) {
    final data = e.response?.data;
    final msg = data is Map
        ? (data['message'] ?? data['error'] ?? e.message ?? 'request failed')
              .toString()
        : (e.message ?? 'request failed');
    return ApiClientException(msg, statusCode: e.response?.statusCode);
  }

  @override
  String toString() => message;
}

final castLinkRepositoryProvider = Provider<CastLinkRepository>(
  (ref) => HttpCastLinkRepository(ref.watch(dioProvider)),
);
