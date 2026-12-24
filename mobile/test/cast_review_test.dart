import 'dart:async';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:immich_swipe/core/cast/cast_link_repository.dart';
import 'package:immich_swipe/core/cast/cast_models.dart';
import 'package:immich_swipe/core/cast/cast_service.dart';
import 'package:immich_swipe/core/secure_store.dart';
import 'package:immich_swipe/data/album_repository.dart';
import 'package:immich_swipe/data/asset_repository.dart';
import 'package:immich_swipe/features/review/review_screen.dart';
import 'package:immich_swipe/models/immich_album.dart';
import 'package:immich_swipe/models/immich_asset.dart';
import 'package:immich_swipe/state/providers.dart';

class _FakeAssetRepo extends AssetRepository {
  _FakeAssetRepo(this.assets) : super(Dio());
  final List<ImmichAsset> assets;
  final List<String> trashed = [];

  @override
  Future<List<ImmichAsset>> searchRandom({
    required int size,
    bool imageOnly = false,
  }) async => assets;

  @override
  Future<MetadataSearchResponse> searchMetadata({
    int page = 1,
    int size = 50,
    String order = 'asc',
    String? assetType,
  }) async => MetadataSearchResponse(items: const []);

  @override
  Future<Uint8List> fetchThumbnail(String id, {String size = 'preview'}) async =>
      throw StateError('no thumbnail in test');

  @override
  Future<Uint8List> fetchOriginal(String id) async => Uint8List(0);

  @override
  Future<void> trash(String id) async => trashed.add(id);

  @override
  Future<void> restore(String id) async {}

  @override
  Future<void> setFavorite(String id, bool value) async {}
}

class _FakeAlbumRepo extends AlbumRepository {
  _FakeAlbumRepo() : super(Dio());

  @override
  Future<List<ImmichAlbum>> listAlbums() async => const [];

  @override
  Future<void> addToAlbum(String albumId, String assetId) async {}
}

class _FakeStore extends SecureStore {
  @override
  Future<Map<String, String?>> readSession() async => {};

  @override
  Future<void> saveSession({
    required String serverUrl,
    required String token,
    required String userName,
    required String mode,
  }) async {}

  @override
  Future<void> clearSession() async {}

  @override
  Future<Set<String>> readReviewed(String serverUrl, String userName) async =>
      <String>{};

  @override
  Future<void> writeReviewed(
    String serverUrl,
    String userName,
    Set<String> ids,
  ) async {}

  @override
  Future<void> addReviewed(String serverUrl, String userName, String id) async {}
}

class _FakeCastPlatform implements CastPlatform {
  _FakeCastPlatform();

  final bool available = true;
  final devicesCtrl = StreamController<List<CastDevice>>.broadcast();
  final stateCtrl = StreamController<CastSessionStatus>.broadcast();
  final mediaCtrl = StreamController<CastMediaStatus>.broadcast();
  final List<String> calls = [];
  final List<CastMediaRequest> loads = [];
  String? selectedDeviceId;

  @override
  Future<bool> isAvailable() async => available;

  @override
  Future<void> startDiscovery() async => calls.add('startDiscovery');

  @override
  Future<void> stopDiscovery() async => calls.add('stopDiscovery');

  @override
  Future<void> selectDevice(String deviceId) async {
    calls.add('selectDevice:$deviceId');
    selectedDeviceId = deviceId;
  }

  @override
  Future<void> disconnect() async => calls.add('disconnect');

  @override
  Future<void> loadMedia(CastMediaRequest request) async => loads.add(request);

  @override
  Stream<List<CastDevice>> get devices => devicesCtrl.stream;

  @override
  Stream<CastSessionStatus> get state => stateCtrl.stream;

  @override
  Stream<CastMediaStatus> get mediaStatus => mediaCtrl.stream;

  @override
  void dispose() {
    devicesCtrl.close();
    stateCtrl.close();
    mediaCtrl.close();
  }
}

class _FakeCastLinkRepo implements CastLinkRepository {
  final Map<String, List<Completer<CastLink>>> requests = {};
  final List<String> requestedAssetIds = [];

  Completer<CastLink> request(String assetId) {
    final c = Completer<CastLink>();
    requests.putIfAbsent(assetId, () => []).add(c);
    requestedAssetIds.add(assetId);
    return c;
  }

  @override
  Future<CastLink> createLink({
    required String assetId,
    required String kind,
  }) {
    final c = Completer<CastLink>();
    requests.putIfAbsent(assetId, () => []).add(c);
    requestedAssetIds.add(assetId);
    return c.future;
  }
}

ImmichAsset _asset(String id, {bool video = false}) => ImmichAsset(
  id: id,
  type: video ? 'VIDEO' : 'IMAGE',
  originalFileName: '$id.${video ? 'mp4' : 'jpg'}',
  fileCreatedAt: '2026-08-01T10:00:00.000Z',
  isFavorite: false,
);

Future<void> _pumpEvents(WidgetTester tester, [int count = 6]) async {
  for (var i = 0; i < count; i++) {
    await tester.pump(Duration.zero);
  }
}

Future<(ProviderContainer, _FakeCastPlatform, _FakeCastLinkRepo)> _pumpReview(
  WidgetTester tester, {
  required List<ImmichAsset> assets,
}) async {
  final platform = _FakeCastPlatform();
  final links = _FakeCastLinkRepo();
  final container = ProviderContainer(
    overrides: [
      dioProvider.overrideWithValue(
        Dio(BaseOptions(baseUrl: 'http://swipe.test/api')),
      ),
      assetRepositoryProvider.overrideWithValue(_FakeAssetRepo(assets)),
      albumRepositoryProvider.overrideWithValue(_FakeAlbumRepo()),
      secureStoreProvider.overrideWithValue(_FakeStore()),
      castPlatformProvider.overrideWithValue(platform),
      castLinkRepositoryProvider.overrideWithValue(links),
    ],
  );
  addTearDown(container.dispose);
  await tester.pumpWidget(
    UncontrolledProviderScope(
      container: container,
      child: const MaterialApp(home: ReviewScreen()),
    ),
  );
  await tester.pump();
  await tester.pump();
  await _pumpEvents(tester);
  await tester.pump();
  return (container, platform, links);
}

void main() {
  testWidgets(
    'connected cast loads current asset and reloads after keep',
    (tester) async {
      final (container, platform, links) = await _pumpReview(
        tester,
        assets: [_asset('a1'), _asset('a2'), _asset('a3')],
      );

      expect(links.requestedAssetIds, contains('a1'));
      links.requests['a1']!.single.complete(
        const CastLink(
          url: 'https://swipe.test/cast/media/token-a1',
          contentType: 'image/jpeg',
          title: 'Immich',
          expiresAt: '2099-01-01T00:00:00Z',
        ),
      );
      await _pumpEvents(tester);
      await tester.pump();

      platform.stateCtrl.add(
        const CastSessionStatus(
          state: CastConnectionState.connected,
          deviceName: 'Living Room TV',
        ),
      );
      await _pumpEvents(tester);
      await tester.pump();
      expect(platform.loads, hasLength(1));
      expect(platform.loads.last.url, contains('token-a1'));
      expect(platform.loads.last.title, 'a1.jpg');

      // Swiping/keeping changes the current asset; a new link is fetched and
      // the already-connected receiver reloads it.
      await container.read(reviewProvider.notifier).keepCurrent();
      await _pumpEvents(tester);
      await tester.pump();
      expect(links.requestedAssetIds.last, 'a2');
      links.requests['a2']!.single.complete(
        const CastLink(
          url: 'https://swipe.test/cast/media/token-a2',
          contentType: 'image/jpeg',
          title: 'Immich',
          expiresAt: '2099-01-01T00:00:00Z',
        ),
      );
      await _pumpEvents(tester);
      await tester.pump();
      expect(platform.loads, hasLength(2));
      expect(platform.loads.last.url, contains('token-a2'));
    },
  );

  testWidgets('stale link responses are ignored after asset changes', (
    tester,
  ) async {
    final (container, platform, links) = await _pumpReview(
      tester,
      assets: [_asset('a1'), _asset('a2'), _asset('a3'), _asset('a4')],
    );

    links.requests['a1']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-a1',
        contentType: 'image/jpeg',
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    platform.stateCtrl.add(
      const CastSessionStatus(
        state: CastConnectionState.connected,
        deviceName: 'TV',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    expect(platform.loads, hasLength(1));

    // Move to a2 and resolve its link so the receiver is on a2.
    await container.read(reviewProvider.notifier).keepCurrent();
    await _pumpEvents(tester);
    links.requests['a2']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-a2',
        contentType: 'image/jpeg',
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    expect(platform.loads, hasLength(2));
    expect(platform.loads.last.url, contains('token-a2'));

    // Move to a3 (link stays pending), then immediately to a4.
    await container.read(reviewProvider.notifier).keepCurrent();
    await _pumpEvents(tester);
    expect(links.requestedAssetIds.last, 'a3');
    await container.read(reviewProvider.notifier).keepCurrent();
    await _pumpEvents(tester);
    expect(links.requestedAssetIds.last, 'a4');
    expect(platform.loads, hasLength(2));

    // a4 resolves first and becomes current.
    links.requests['a4']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-a4',
        contentType: 'image/jpeg',
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    expect(platform.loads, hasLength(3));
    expect(platform.loads.last.url, contains('token-a4'));

    // Stale a3 resolves (and an error variant would be ignored too) after a4:
    // it must neither reload nor replace the current cast media.
    links.requests['a3']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-a3',
        contentType: 'image/jpeg',
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    expect(platform.loads, hasLength(3));
    expect(platform.loads.last.url, contains('token-a4'));
  });

  testWidgets('video assets request a video cast link', (tester) async {
    final (_, platform, links) = await _pumpReview(
      tester,
      assets: [_asset('v1', video: true)],
    );
    expect(platform.available, isTrue);
    expect(links.requestedAssetIds, contains('v1'));
    links.requests['v1']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-v1',
        contentType: 'video/mp4',
        isVideo: true,
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
  });

  testWidgets('disconnect clears current cast media and ignores reloads', (
    tester,
  ) async {
    final (container, platform, links) = await _pumpReview(
      tester,
      assets: [_asset('a1'), _asset('a2')],
    );
    links.requests['a1']!.single.complete(
      const CastLink(
        url: 'https://swipe.test/cast/media/token-a1',
        contentType: 'image/jpeg',
        expiresAt: '2099-01-01T00:00:00Z',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    platform.stateCtrl.add(
      const CastSessionStatus(
        state: CastConnectionState.connected,
        deviceName: 'TV',
      ),
    );
    await _pumpEvents(tester);
    await tester.pump();
    expect(platform.loads, hasLength(1));

    platform.stateCtrl.add(const CastSessionStatus(state: CastConnectionState.idle));
    await _pumpEvents(tester);
    await tester.pump();
    await _pumpEvents(tester);
    expect(container.read(castControllerProvider).isConnected, isFalse);
    expect(container.read(castServiceProvider).currentMedia, isNull);
  });
}
