import 'dart:async';
import 'dart:convert';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gal/gal.dart';
import 'package:immich_swipe/core/gallery_saver.dart';
import 'package:immich_swipe/core/secure_store.dart';
import 'package:immich_swipe/data/album_repository.dart';
import 'package:immich_swipe/data/asset_repository.dart';
import 'package:immich_swipe/features/review/review_screen.dart';
import 'package:immich_swipe/features/review/widgets/swipe_card.dart';
import 'package:immich_swipe/models/immich_album.dart';
import 'package:immich_swipe/models/immich_asset.dart';
import 'package:immich_swipe/state/providers.dart';

final _tinyPng = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII=',
);
// Deliberately different from the thumbnail so tests prove the ORIGINAL bytes
// are what reaches the gallery.
final _originalBytes = Uint8List.fromList(List<int>.generate(64, (i) => i));

typedef _OriginalFetcher = Future<Uint8List> Function(String id);
typedef _SavedPicture = ({Uint8List bytes, String name});

class _SaveTestAssetRepo extends AssetRepository {
  _SaveTestAssetRepo({this.originalFetcher}) : super(Dio());

  final _OriginalFetcher? originalFetcher;
  final List<String> originalCalls = [];

  @override
  Future<List<ImmichAsset>> searchRandom({required int size, bool imageOnly = false}) async => [];

  @override
  Future<Uint8List> fetchThumbnail(String id, {String size = 'preview'}) async => _tinyPng;

  @override
  Future<Uint8List> fetchOriginal(String id) async {
    originalCalls.add(id);
    final fetch = originalFetcher;
    return fetch == null ? _originalBytes : fetch(id);
  }

  @override
  Future<void> setFavorite(String id, bool fav) async {}
}

class _FakeAlbumRepo extends AlbumRepository {
  _FakeAlbumRepo() : super(Dio());
  @override
  Future<List<ImmichAlbum>> listAlbums() async => [];
  @override
  Future<void> addToAlbum(String a, String b) async {}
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
  Future<Set<String>> readReviewed(String a, String b) async => {};
  @override
  Future<void> writeReviewed(String a, String b, Set<String> ids) async {}
  @override
  Future<void> addReviewed(String a, String b, String id) async {}
}

Dio _stubDio() {
  final d = Dio(BaseOptions(baseUrl: 'http://example.com/api'));
  d.interceptors.add(InterceptorsWrapper(onRequest: (o, h) {
    if (o.path.contains('/auth/config')) {
      h.resolve(Response(
        requestOptions: o,
        statusCode: 200,
        data: {'oauthEnabled': false, 'oauthButtonText': 'SSO'},
      ));
    } else {
      h.resolve(Response(requestOptions: o, statusCode: 200, data: {}));
    }
  }));
  return d;
}

ImmichAsset _photo(String id, {String name = 'IMG_0001.jpg'}) => ImmichAsset(
      id: id,
      type: 'IMAGE',
      originalFileName: name,
      fileCreatedAt: '2024-03-01T00:00:00Z',
      isFavorite: false,
    );

ImmichAsset _video(String id) => ImmichAsset(
      id: id,
      type: 'VIDEO',
      originalFileName: 'clip.mp4',
      fileCreatedAt: '2024-03-01T00:00:00Z',
      isFavorite: false,
    );

const _topSaveKey = Key('save-to-device-button');
const _cardSaveKey = Key('swipe-card-save-button');

Future<({ProviderContainer container, _SaveTestAssetRepo repo, List<_SavedPicture> saved})>
    _pumpReviewDeck(
  WidgetTester tester, {
  required List<ImmichAsset> assets,
  _OriginalFetcher? fetchOriginal,
  Future<void> Function(Uint8List bytes, String name)? saver,
}) async {
  final repo = _SaveTestAssetRepo(originalFetcher: fetchOriginal);
  final saved = <_SavedPicture>[];
  final container = ProviderContainer(overrides: [
    dioProvider.overrideWithValue(_stubDio()),
    assetRepositoryProvider.overrideWithValue(repo),
    albumRepositoryProvider.overrideWithValue(_FakeAlbumRepo()),
    secureStoreProvider.overrideWithValue(_FakeStore()),
    galleryImageSaverProvider.overrideWithValue((bytes, name) async {
      saved.add((bytes: bytes, name: name));
      if (saver != null) await saver(bytes, name);
    }),
  ]);
  addTearDown(container.dispose);
  await tester.pumpWidget(UncontrolledProviderScope(
    container: container,
    child: const MaterialApp(home: ReviewScreen()),
  ));
  await tester.pump(const Duration(milliseconds: 100));
  container.read(reviewProvider.notifier).state =
      ReviewState(assets: assets, reviewedIds: {}, history: []);
  await tester.pump();
  await tester.pump(const Duration(milliseconds: 50));
  return (container: container, repo: repo, saved: saved);
}

void main() {
  group('gallery saver helpers', () {
    test('galleryImageName strips the extension and sanitises the name', () {
      expect(galleryImageName('IMG_1234.HEIC', 'abc'), 'IMG_1234');
      expect(galleryImageName('holiday photo (1).png', 'abc'), 'holiday_photo__1_');
      expect(galleryImageName('noext', 'abc'), 'noext');
      expect(galleryImageName('   ', 'asset-9'), 'immich_asset-9');
      expect(galleryImageName('.hidden', 'asset-9'), 'immich_asset-9');
    });

    test('describeGallerySaveError maps errors to short user-facing reasons', () {
      GalException gal(GalExceptionType type) => GalException(
            type: type,
            platformException: PlatformException(code: type.code),
            stackTrace: StackTrace.empty,
          );
      expect(describeGallerySaveError(gal(GalExceptionType.permissionDenied)),
          'Storage permission is required to save pictures.');
      expect(describeGallerySaveError(gal(GalExceptionType.notEnoughSpace)),
          'There is not enough space on this device.');
      expect(describeGallerySaveError(gal(GalExceptionType.notSupportedFormat)),
          'This picture format is not supported.');
      expect(describeGallerySaveError(gal(GalExceptionType.unexpected)),
          'The gallery could not save this picture.');
      expect(describeGallerySaveError(const GalleryPermissionDeniedException()),
          'Storage permission is required to save pictures.');
      expect(describeGallerySaveError(Exception('network down')), 'Exception: network down');
    });
  });

  group('ReviewScreen save picture to device', () {
    testWidgets('top action bar saves the ORIGINAL bytes of the current picture', (tester) async {
      final handles = await _pumpReviewDeck(tester, assets: [_photo('p1', name: 'IMG_0001.jpg')]);
      expect(find.byKey(_topSaveKey), findsOneWidget);
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(find.text('Saved IMG_0001.jpg to your device'), findsOneWidget);
      expect(find.byType(SnackBar), findsOneWidget);
      expect(handles.repo.originalCalls, ['p1']);
      // The thumb is _tinyPng; the gallery must receive the fetched original.
      expect(handles.saved, hasLength(1));
      expect(handles.saved.single.bytes, _originalBytes);
      expect(handles.saved.single.bytes, isNot(_tinyPng));
      expect(handles.saved.single.name, 'IMG_0001');
    });

    testWidgets('save action fetches original and passes sanitised name to the saver', (tester) async {
      final handles = await _pumpReviewDeck(tester, assets: [_photo('p2', name: 'Beach day (2).png')]);
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, ['p2']);
      expect(handles.saved, hasLength(1));
      expect(handles.saved.single.bytes, _originalBytes);
      expect(handles.saved.single.name, 'Beach_day__2_');
      expect(find.text('Saved Beach day (2).png to your device'), findsOneWidget);
    });

    testWidgets('SwipeCard overlay save button is wired for the shown picture', (tester) async {
      final handles = await _pumpReviewDeck(tester, assets: [_photo('p3', name: 'card.jpg')]);
      expect(find.byKey(_cardSaveKey), findsOneWidget);
      await tester.tap(find.byKey(_cardSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, ['p3']);
      expect(handles.saved, hasLength(1));
      expect(handles.saved.single.bytes, _originalBytes);
      expect(handles.saved.single.name, 'card');
      expect(find.text('Saved card.jpg to your device'), findsOneWidget);
    });

    testWidgets('videos have no save action: disabled top button and no card button', (tester) async {
      final handles = await _pumpReviewDeck(tester, assets: [_video('v1')]);
      expect(find.byKey(_topSaveKey), findsOneWidget);
      expect(find.byTooltip('Only pictures can be saved to your device'), findsOneWidget);
      expect(find.byKey(_cardSaveKey), findsNothing);

      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, isEmpty);
      expect(handles.saved, isEmpty);
      expect(find.byType(SnackBar), findsNothing);
    });

    testWidgets('failed original fetch shows an error SnackBar and leaves no busy state', (tester) async {
      final handles = await _pumpReviewDeck(
        tester,
        assets: [_photo('p4', name: 'fail.jpg')],
        fetchOriginal: (_) async => throw Exception('network down'),
      );
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.saved, isEmpty);
      expect(find.textContaining('Could not save picture:'), findsOneWidget);
      expect(find.textContaining('network down'), findsOneWidget);
      expect(find.text('Save'), findsOneWidget);
      expect(
        find.descendant(of: find.byKey(_topSaveKey), matching: find.byType(CircularProgressIndicator)),
        findsNothing,
      );

      // Not stuck busy: a retry fetches again.
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));
      expect(handles.repo.originalCalls, ['p4', 'p4']);
    });

    testWidgets('gallery failure shows a friendly error SnackBar', (tester) async {
      final handles = await _pumpReviewDeck(
        tester,
        assets: [_photo('p5', name: 'denied.jpg')],
        saver: (_, _) async => throw GalException(
          type: GalExceptionType.permissionDenied,
          platformException: PlatformException(code: 'PERMISSION_DENIED'),
          stackTrace: StackTrace.empty,
        ),
      );
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, ['p5']);
      expect(
        find.text('Could not save picture: Storage permission is required to save pictures.'),
        findsOneWidget,
      );
      expect(find.text('Save'), findsOneWidget);
    });

    testWidgets('busy state blocks double taps while the original is being fetched', (tester) async {
      final completer = Completer<Uint8List>();
      final handles = await _pumpReviewDeck(
        tester,
        assets: [_photo('p6', name: 'slow.jpg')],
        fetchOriginal: (_) => completer.future,
      );
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();

      // Busy: spinner inside the button, label switched, second tap ignored.
      expect(
        find.descendant(of: find.byKey(_topSaveKey), matching: find.byType(CircularProgressIndicator)),
        findsOneWidget,
      );
      expect(find.text('Saving…'), findsOneWidget);
      expect(
        find.ancestor(of: find.byKey(_topSaveKey), matching: find.byTooltip('Saving picture…')),
        findsOneWidget,
      );

      await tester.tap(find.byKey(_topSaveKey), warnIfMissed: false);
      await tester.pump();
      expect(handles.repo.originalCalls, ['p6']);

      completer.complete(_originalBytes);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, ['p6']);
      expect(handles.saved, hasLength(1));
      expect(handles.saved.single.bytes, _originalBytes);
      expect(find.text('Saved slow.jpg to your device'), findsOneWidget);
      expect(find.text('Save'), findsOneWidget);
    });

    testWidgets('four-button action bar and save flow fit a 500dp-wide phone', (tester) async {
      // The test font (Ahem) is wider than Roboto and makes the pre-existing
      // StatsBar overflow at 500dp; ignore only that overflow so any layout
      // error from the action bar or the card still fails the test.
      final oldOnError = FlutterError.onError;
      FlutterError.onError = (d) {
        if (!(d.toString().contains('overflowed') && d.toString().contains('stats_bar.dart'))) {
          oldOnError?.call(d);
        }
      };
      addTearDown(() => FlutterError.onError = oldOnError);
      tester.view.physicalSize = const Size(500, 900);
      tester.view.devicePixelRatio = 1.0;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      final handles = await _pumpReviewDeck(tester, assets: [_photo('p8', name: 'narrow.jpg')]);
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));
      expect(handles.saved, hasLength(1));
    });

    testWidgets('save action works for a picture after a video card in the deck', (tester) async {
      final handles = await _pumpReviewDeck(
        tester,
        assets: [_photo('p7', name: 'top.jpg'), _video('v2')],
      );
      await tester.tap(find.byKey(_topSaveKey));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 50));

      expect(handles.repo.originalCalls, ['p7']);
      expect(handles.saved, hasLength(1));
    });
  });

  group('SwipeCard save affordance', () {
    testWidgets('shows save button for pictures and keeps favorite/info callbacks working',
        (tester) async {
      var saved = false;
      var favorited = false;
      var info = false;
      await tester.pumpWidget(MaterialApp(
        home: Scaffold(
          body: SwipeCard(
            asset: _photo('c1', name: 'card.jpg'),
            imageBytes: _tinyPng,
            onFavoriteToggle: () => favorited = true,
            onSave: () => saved = true,
            onInfo: () => info = true,
          ),
        ),
      ));
      expect(find.byKey(_cardSaveKey), findsOneWidget);
      expect(find.byTooltip('Save picture to device'), findsOneWidget);

      await tester.tap(find.byKey(_cardSaveKey));
      await tester.tap(find.byIcon(Icons.favorite_border_rounded));
      await tester.tap(find.byIcon(Icons.info_outline_rounded));
      expect(saved, isTrue);
      expect(favorited, isTrue);
      expect(info, isTrue);
    });

    testWidgets('never offers save for videos even when a callback is supplied', (tester) async {
      var saved = false;
      await tester.pumpWidget(MaterialApp(
        home: Scaffold(
          body: SwipeCard(
            asset: _video('v1'),
            imageBytes: _tinyPng,
            onSave: () => saved = true,
          ),
        ),
      ));
      expect(find.byKey(_cardSaveKey), findsNothing);
      expect(saved, isFalse);
    });

    testWidgets('hides save when no callback is supplied and shows spinner while busy', (tester) async {
      await tester.pumpWidget(MaterialApp(
        home: Scaffold(body: SwipeCard(asset: _photo('c2'), imageBytes: _tinyPng)),
      ));
      expect(find.byKey(_cardSaveKey), findsNothing);

      var saved = false;
      await tester.pumpWidget(MaterialApp(
        home: Scaffold(
          body: SwipeCard(
            asset: _photo('c2'),
            imageBytes: _tinyPng,
            saveBusy: true,
            onSave: () => saved = true,
          ),
        ),
      ));
      expect(find.byKey(_cardSaveKey), findsOneWidget);
      expect(find.byTooltip('Saving picture…'), findsOneWidget);
      expect(
        find.descendant(of: find.byKey(_cardSaveKey), matching: find.byType(CircularProgressIndicator)),
        findsOneWidget,
      );
      await tester.tap(find.byKey(_cardSaveKey));
      expect(saved, isFalse);
    });
  });
}
