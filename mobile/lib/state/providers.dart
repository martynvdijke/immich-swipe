import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_riverpod/legacy.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:dio/dio.dart';

import '../core/api_client.dart';
import '../core/device_pairing.dart';
import '../core/secure_store.dart';
import '../src/telemetry/telemetry.dart';
import '../data/auth_repository.dart';
import '../data/asset_repository.dart';
import '../data/album_repository.dart';
import '../models/immich_asset.dart';
import '../models/immich_album.dart';
import '../models/session.dart';
import 'push_provider.dart';

// ------------------------------------------------------------------
// Core
// ------------------------------------------------------------------
final secureStoreProvider = Provider<SecureStore>((ref) => SecureStore());

/// Builds the Dio client for a given swipe-backend URL. Overridable in tests so
/// auth flows can be exercised without real sockets.
typedef AuthDioFactory = Dio Function(String serverUrl, String? token);
final authDioFactoryProvider = Provider<AuthDioFactory>(
  (ref) =>
      (serverUrl, token) => ApiClient(serverUrl: serverUrl, token: token).dio,
);

/// Builds the Dio client for device-pairing calls at the backend root (not
/// `/api`). Overridable in tests so pairing flows need no real sockets.
typedef DevicePairingDioFactory = Dio Function(String serverUrl);
final devicePairingDioFactoryProvider = Provider<DevicePairingDioFactory>(
  (ref) =>
      (serverUrl) => Dio(
        BaseOptions(
          baseUrl: normalizePairingServerUrl(serverUrl),
          connectTimeout: const Duration(seconds: 15),
          receiveTimeout: const Duration(seconds: 30),
          headers: {'Accept': 'application/json'},
        ),
      ),
);

class SessionState {
  SessionState({
    this.session,
    this.oauthConfig,
    this.loading = false,
    this.error,
    this.needsApiKey = false,
    this.configError,
    this.configChecked = false,
  });

  final SessionInfo? session;
  final AuthConfig? oauthConfig;
  final bool loading;
  final String? error;
  final bool needsApiKey;

  /// The last `GET /auth/config` failure (network, TLS, HTTP error). Distinct
  /// from [error] (login/API failures) so the login screen can show "could not
  /// check SSO" instead of falsely claiming SSO is disabled.
  final String? configError;

  /// True after at least one successful config probe for the current URL.
  final bool configChecked;

  bool get isLoggedIn => session != null;
  static const _unset = Object();
  SessionState copyWith({
    SessionInfo? session,
    AuthConfig? oauthConfig,
    bool? loading,
    Object? error = _unset,
    bool? needsApiKey,
    Object? configError = _unset,
    bool? configChecked,
  }) => SessionState(
    session: session ?? this.session,
    oauthConfig: oauthConfig ?? this.oauthConfig,
    loading: loading ?? this.loading,
    error: error == _unset ? this.error : error as String?,
    needsApiKey: needsApiKey ?? this.needsApiKey,
    configError: configError == _unset
        ? this.configError
        : configError as String?,
    configChecked: configChecked ?? this.configChecked,
  );
}

class SessionNotifier extends StateNotifier<SessionState> {
  SessionNotifier(this.ref) : super(SessionState()) {
    _restore();
  }
  final Ref ref;

  Dio _dioFor(String serverUrl, String? token) =>
      ref.read(authDioFactoryProvider)(serverUrl, token);

  Future<void> _restore() async {
    final store = ref.read(secureStoreProvider);
    Map<String, String?> s;
    try {
      s = await store.readSession();
    } catch (e) {
      // The Keystore entry could not be read/decrypted — typically after an
      // Android backup restored SharedPreferences without the Keystore key, or
      // after a Keystore reset. Drop the unreadable keys so the app falls back
      // to the login screen instead of crashing or hanging on a blank screen.
      Telemetry.countError('secure_store_restore_failed');
      if (kDebugMode) debugPrint('Session restore failed: $e');
      try {
        await store.clearSession();
      } catch (_) {
        // Nothing else to do; the next successful login overwrites the keys.
      }
      if (!mounted) return;
      state = SessionState(oauthConfig: state.oauthConfig);
      return;
    }
    if (!mounted) return;
    final url = s['serverUrl'];
    final token = s['token'];
    final user = s['userName'];
    final mode = s['mode'];
    if (url != null && token != null && user != null) {
      final sess = SessionInfo(
        serverUrl: url,
        token: token,
        userName: user,
        mode: mode ?? 'apiKey',
      );
      state = SessionState(
        session: sess,
        oauthConfig: state.oauthConfig,
        configError: state.configError,
        configChecked: state.configChecked,
      );
      // Validate in the background so an offline start still reaches the deck;
      // only a definite 401/428 signs the user out (see _validateRestoredSession).
      unawaited(_validateRestoredSession(sess));
      await fetchConfig();
    }
    // No restored session: leave oauthConfig null. Never probe a default/loopback
    // address on a fresh install.
  }

  /// Best-effort check of a restored session against `GET /auth/session`.
  ///
  /// Only a definite 401 (session gone) or 428 (API key required) changes the
  /// app state; network/TLS/timeout failures never sign the user out, so a
  /// transient outage cannot force a re-login.
  Future<void> _validateRestoredSession(SessionInfo sess) async {
    try {
      final repo = AuthRepository(_dioFor(sess.serverUrl, sess.token));
      await repo.sessionInfo();
    } on AppException catch (e) {
      if (!mounted) return;
      if (e.statusCode == 401 || e.statusCode == 428) {
        await handleAuthError(e);
      }
    } catch (_) {
      // Never let validation break an otherwise working restored session.
    }
  }

  Future<void> fetchConfig() async {
    await fetchConfigFor(state.session?.serverUrl);
  }

  /// Fetches `GET /auth/config` for [serverUrl].
  ///
  /// Returns `false` without any network request when the URL is null/empty, and
  /// `false` when the request fails. Never falls back to a default address.
  Future<bool> fetchConfigFor(String? serverUrl) async {
    final url = serverUrl?.trim() ?? '';
    if (url.isEmpty) return false;
    try {
      final dio = _dioFor(url, state.session?.token);
      final repo = AuthRepository(dio);
      final cfg = await repo.getConfig();
      if (!mounted) return false;
      state = SessionState(
        session: state.session,
        oauthConfig: cfg,
        loading: false,
        needsApiKey: state.needsApiKey,
        error: state.error,
        configChecked: true,
      );
      return true;
    } on AppException catch (e) {
      if (!mounted) return false;
      state = SessionState(
        session: state.session,
        loading: false,
        needsApiKey: state.needsApiKey,
        error: state.error,
        configError: e.message.isEmpty ? e.code : e.message,
        configChecked: true,
      );
      return false;
    } catch (e) {
      if (!mounted) return false;
      state = SessionState(
        session: state.session,
        loading: false,
        needsApiKey: state.needsApiKey,
        error: state.error,
        configError: e.toString(),
        configChecked: true,
      );
      return false;
    }
  }

  /// Clears per-user in-memory state so another account never sees the previous
  /// user's deck or swipe counters.
  void _resetUserScopedState() {
    ref.read(statsProvider.notifier).reset();
    ref.read(reviewProvider.notifier).reset();
  }

  Future<void> handleAuthError(AppException e) async {
    if (e.statusCode == 401 || e.code == 'unauthorized') {
      await ref.read(secureStoreProvider).clearSession();
      _resetUserScopedState();
      state = SessionState(oauthConfig: state.oauthConfig);
    } else if (e.statusCode == 428 || e.code == 'api_key_required') {
      state = SessionState(
        session: state.session,
        oauthConfig: state.oauthConfig,
        needsApiKey: true,
        error: 'api_key_required',
      );
    }
  }

  Future<void> clearSessionLocal() async {
    await ref.read(secureStoreProvider).clearSession();
    _resetUserScopedState();
    state = SessionState(oauthConfig: state.oauthConfig);
  }

  /// Drops the cached OAuth config (e.g. the user edited the server URL).
  void clearOauthConfig() {
    state = SessionState(
      session: state.session,
      needsApiKey: state.needsApiKey,
      error: state.error,
    );
  }

  Future<void> login({
    required String serverUrl,
    required String userName,
    required String password,
  }) async {
    state = SessionState(
      session: state.session,
      oauthConfig: state.oauthConfig,
      loading: true,
    );
    try {
      final dio = _dioFor(serverUrl, null);
      final repo = AuthRepository(dio);
      final r = await repo.login(userName: userName, password: password);
      // The typed URL is the immich-swipe backend base. `r.serverUrl` is the
      // Immich server resolved by the backend and must never become the API base.
      final sess = SessionInfo(
        serverUrl: serverUrl,
        token: r.token,
        userName: r.userName,
        mode: r.mode,
      );
      await ref
          .read(secureStoreProvider)
          .saveSession(
            serverUrl: sess.serverUrl,
            token: sess.token,
            userName: sess.userName,
            mode: sess.mode,
          );
      if (!r.hasApiKey) {
        state = SessionState(
          session: sess,
          oauthConfig: state.oauthConfig,
          needsApiKey: true,
          error: 'api_key_required',
        );
      } else {
        state = SessionState(session: sess, oauthConfig: state.oauthConfig);
      }
    } on AppException catch (e) {
      state = SessionState(
        session: state.session,
        oauthConfig: state.oauthConfig,
        error: '${e.code}:${e.message}',
        needsApiKey: e.code == 'api_key_required' || e.statusCode == 428,
      );
      rethrow;
    } finally {
      if (state.loading) {
        state = SessionState(
          session: state.session,
          oauthConfig: state.oauthConfig,
          error: state.error,
          needsApiKey: state.needsApiKey,
        );
      }
    }
  }

  Future<void> createAccount({
    required String serverUrl,
    required String userName,
    required String password,
    String? apiKey,
  }) async {
    state = SessionState(
      session: state.session,
      oauthConfig: state.oauthConfig,
      loading: true,
    );
    try {
      final dio = _dioFor(serverUrl, null);
      final repo = AuthRepository(dio);
      final r = await repo.createAccount(
        userName: userName,
        password: password,
        apiKey: apiKey,
      );
      final sess = SessionInfo(
        serverUrl: serverUrl,
        token: r.token,
        userName: r.userName,
        mode: r.mode,
      );
      await ref
          .read(secureStoreProvider)
          .saveSession(
            serverUrl: sess.serverUrl,
            token: sess.token,
            userName: sess.userName,
            mode: sess.mode,
          );
      state = SessionState(session: sess, oauthConfig: state.oauthConfig);
    } on AppException catch (e) {
      state = SessionState(
        session: state.session,
        oauthConfig: state.oauthConfig,
        error: '${e.code}:${e.message}',
      );
      rethrow;
    }
  }

  Future<void> setApiKey(String apiKey) async {
    final s = state.session;
    if (s == null) throw Exception('Not logged in');
    final repo = AuthRepository(_dioFor(s.serverUrl, s.token));
    await repo.setApiKey(apiKey);
    state = SessionState(
      session: s,
      oauthConfig: state.oauthConfig,
      needsApiKey: false,
    );
  }

  Future<Map<String, dynamic>> oauthStart({required String serverUrl}) async {
    final s = state.session;
    final url = serverUrl.trim().isNotEmpty
        ? serverUrl.trim()
        : (s?.serverUrl ?? '');
    if (url.isEmpty) {
      throw AppException('server_url_required', 'Enter your server URL first');
    }
    final dio = _dioFor(url, s?.token);
    return AuthRepository(dio).oauthStart();
  }

  Future<void> oauthFinish(String code, {required String serverUrl}) async {
    final url = serverUrl.trim().isNotEmpty
        ? serverUrl.trim()
        : (state.session?.serverUrl ?? '');
    if (url.isEmpty) {
      throw AppException('server_url_required', 'Enter your server URL first');
    }
    final dio = _dioFor(url, null);
    final r = await AuthRepository(dio).oauthFinish(code);
    // Persist the swipe backend URL, never the Immich server URL in the response.
    final sess = SessionInfo(
      serverUrl: url,
      token: r.token,
      userName: r.userName,
      mode: r.mode,
    );
    await ref
        .read(secureStoreProvider)
        .saveSession(
          serverUrl: sess.serverUrl,
          token: sess.token,
          userName: sess.userName,
          mode: sess.mode,
        );
    state = SessionState(session: sess, oauthConfig: state.oauthConfig);
  }

  /// Completes a six-character device pairing approval by persisting the
  /// session token the backend returned through the same storage/state path
  /// as password and OAuth logins.
  Future<void> completeDevicePairing({
    required String serverUrl,
    required PairingApproved approved,
  }) async {
    final url = serverUrl.trim();
    if (url.isEmpty) {
      throw AppException('server_url_required', 'Enter your server URL first');
    }
    final sess = SessionInfo(
      serverUrl: url,
      token: approved.token,
      userName: approved.userName,
      mode: approved.mode,
    );
    await ref
        .read(secureStoreProvider)
        .saveSession(
          serverUrl: sess.serverUrl,
          token: sess.token,
          userName: sess.userName,
          mode: sess.mode,
        );
    if (approved.mode == 'apiKey' && !approved.hasApiKey) {
      state = SessionState(
        session: sess,
        oauthConfig: state.oauthConfig,
        needsApiKey: true,
        error: 'api_key_required',
      );
    } else {
      state = SessionState(session: sess, oauthConfig: state.oauthConfig);
    }
  }

  /// Erases the app-local account and all swipe sessions for the signed-in
  /// user. [confirm] must exactly match the current user name (the backend
  /// enforces this too). On success the local session is removed immediately so
  /// the app returns to the login screen.
  Future<void> deleteAccount({required String confirm}) async {
    final s = state.session;
    if (s == null) {
      throw AppException('unauthorized', 'Not signed in', statusCode: 401);
    }
    try {
      await AuthRepository(_dioFor(s.serverUrl, s.token))
          .deleteAccount(confirm: confirm);
    } on AppException catch (e) {
      if (e.statusCode == 401 || e.code == 'unauthorized') {
        await ref.read(secureStoreProvider).clearSession();
        _resetUserScopedState();
        state = SessionState(oauthConfig: state.oauthConfig);
      }
      rethrow;
    }
    // Erase on-device personal data too: the persisted reviewed-photo IDs, the
    // in-memory deck, and the counters. The backend has already deleted its copy,
    // so a local storage failure must not leave the app looking signed in.
    try {
      await ref
          .read(secureStoreProvider)
          .clearReviewed(s.serverUrl, s.userName);
    } catch (_) {}
    await ref.read(secureStoreProvider).clearSession();
    _resetUserScopedState();
    state = SessionState(oauthConfig: state.oauthConfig);
  }

  Future<void> logout() async {
    final s = state.session;
    if (s != null) {
      // Unregister this installation's push token for the account before the
      // session is revoked; the device's notification choice is kept.
      if (ref.read(pushProvider.exists)) {
        try {
          await ref.read(pushProvider.notifier).unregister();
        } catch (_) {}
      }
      try {
        await AuthRepository(_dioFor(s.serverUrl, s.token)).logout();
      } catch (_) {}
    }
    await ref.read(secureStoreProvider).clearSession();
    _resetUserScopedState();
    state = SessionState(oauthConfig: state.oauthConfig);
  }
}

final sessionProvider = StateNotifierProvider<SessionNotifier, SessionState>(
  (ref) => SessionNotifier(ref),
);

// Dio bound to current session (or unauthenticated fallback)
final dioProvider = Provider<Dio>((ref) {
  final sess = ref.watch(sessionProvider).session;
  final url = sess?.serverUrl ?? '';
  return ApiClient(serverUrl: url, token: sess?.token).dio;
});

final authRepositoryProvider = Provider<AuthRepository>(
  (ref) => AuthRepository(ref.watch(dioProvider)),
);
final assetRepositoryProvider = Provider<AssetRepository>(
  (ref) => AssetRepository(ref.watch(dioProvider)),
);
final albumRepositoryProvider = Provider<AlbumRepository>(
  (ref) => AlbumRepository(ref.watch(dioProvider)),
);

// ------------------------------------------------------------------
// Settings
// ------------------------------------------------------------------
class SettingsState {
  SettingsState({this.skipVideos = false});
  final bool skipVideos;
  SettingsState copyWith({bool? skipVideos}) =>
      SettingsState(skipVideos: skipVideos ?? this.skipVideos);
}

class SettingsNotifier extends StateNotifier<SettingsState> {
  SettingsNotifier(this.ref) : super(SettingsState()) {
    _restore();
  }
  final Ref ref;
  Future<void> _restore() async {
    try {
      final v = await ref.read(secureStoreProvider).readSkipVideos();
      state = SettingsState(skipVideos: v);
    } catch (_) {}
  }

  Future<void> setSkipVideos(bool v) async {
    state = state.copyWith(skipVideos: v);
    try {
      await ref.read(secureStoreProvider).writeSkipVideos(v);
    } catch (_) {}
  }
}

final settingsProvider = StateNotifierProvider<SettingsNotifier, SettingsState>(
  (ref) => SettingsNotifier(ref),
);

// ------------------------------------------------------------------
// Stats
// ------------------------------------------------------------------
class StatsState {
  StatsState({this.kept = 0, this.trashed = 0, this.freedBytes = 0});
  final int kept;
  final int trashed;
  final int freedBytes;
  StatsState copyWith({int? kept, int? trashed, int? freedBytes}) => StatsState(
    kept: kept ?? this.kept,
    trashed: trashed ?? this.trashed,
    freedBytes: freedBytes ?? this.freedBytes,
  );
}

class StatsNotifier extends StateNotifier<StatsState> {
  StatsNotifier() : super(StatsState());
  void incKept() => state = state.copyWith(kept: state.kept + 1);
  void incTrashed({int bytes = 0}) => state = state.copyWith(
    trashed: state.trashed + 1,
    freedBytes: state.freedBytes + bytes,
  );
  void decKept() =>
      state = state.copyWith(kept: (state.kept - 1).clamp(0, 1 << 30));
  void decTrashed({int bytes = 0}) => state = state.copyWith(
    trashed: (state.trashed - 1).clamp(0, 1 << 30),
    freedBytes: (state.freedBytes - bytes).clamp(0, 1 << 60),
  );
  void reset() => state = StatsState();
}

final statsProvider = StateNotifierProvider<StatsNotifier, StatsState>(
  (ref) => StatsNotifier(),
);

// ------------------------------------------------------------------
// Quick albums
// ------------------------------------------------------------------
final quickAlbumsProvider = FutureProvider<List<ImmichAlbum>>((ref) async {
  final repo = ref.watch(albumRepositoryProvider);
  if (ref.watch(sessionProvider).session == null) return [];
  return repo.listAlbums();
});

// ------------------------------------------------------------------
// Review feed
// ------------------------------------------------------------------
enum ReviewActionType { keep, trash }

class ReviewHistoryEntry {
  ReviewHistoryEntry({
    required this.asset,
    required this.type,
    this.freedBytes = 0,
  });
  final ImmichAsset asset;
  final ReviewActionType type;
  final int freedBytes;
}

class ReviewState {
  ReviewState({
    this.assets = const [],
    this.loading = false,
    this.error,
    this.history = const [],
    this.reviewedIds = const {},
    this.noCandidates = false,
  });
  final List<ImmichAsset> assets;
  final bool loading;
  final String? error;
  final List<ReviewHistoryEntry> history;
  final Set<String> reviewedIds;
  final bool noCandidates;
  static const _unset = Object();
  ReviewState copyWith({
    List<ImmichAsset>? assets,
    bool? loading,
    Object? error = _unset,
    List<ReviewHistoryEntry>? history,
    Set<String>? reviewedIds,
    bool? noCandidates,
  }) => ReviewState(
    assets: assets ?? this.assets,
    loading: loading ?? this.loading,
    error: error == _unset ? this.error : error as String?,
    history: history ?? this.history,
    reviewedIds: reviewedIds ?? this.reviewedIds,
    noCandidates: noCandidates ?? this.noCandidates,
  );

  /// Explicitly clears [error] (copyWith(error: null) also works via sentinel).
  ReviewState clearError() => copyWith(error: null);
}

class ReviewNotifier extends StateNotifier<ReviewState> {
  ReviewNotifier(this.ref) : super(ReviewState());
  final Ref ref;

  bool _fetching = false;
  int _epoch = 0;
  static const int _randomMaxAttempts = 20;

  Set<String> get reviewedIds => state.reviewedIds;

  /// Drops the current deck/history and cancels in-flight fetches, so a
  /// different account cannot briefly see the previous user's photos.
  void reset() {
    _bumpEpoch();
    state = ReviewState();
  }

  void _bumpEpoch() => _epoch++;

  Future<void> _handleApiError(Object e) async {
    if (e is AppException) {
      await ref.read(sessionProvider.notifier).handleAuthError(e);
      if (e.statusCode == 401 || e.statusCode == 428) return;
    }
  }

  Future<void> loadInitial() async {
    if (_fetching) return;
    _fetching = true;
    _bumpEpoch();
    final epoch = _epoch;
    state = state.copyWith(loading: true, error: null, noCandidates: false);
    try {
      final sess = ref.read(sessionProvider).session;
      if (sess != null) {
        final stored = await ref
            .read(secureStoreProvider)
            .readReviewed(sess.serverUrl, sess.userName);
        if (_epoch != epoch) return;
        state = state.copyWith(reviewedIds: stored);
      }
      await _fetchMore(need: 5, epoch: epoch);
    } catch (e) {
      if (_epoch == epoch) state = state.copyWith(error: e.toString());
    } finally {
      if (_epoch == epoch) state = state.copyWith(loading: false);
      _fetching = false;
    }
  }

  Future<void> _fetchMore({int need = 5, int? epoch}) async {
    final myEpoch = epoch ?? _epoch;
    final repo = ref.read(assetRepositoryProvider);
    final skipVideos = ref.read(settingsProvider).skipVideos;
    final existing = state.assets.length;
    if (existing >= need) return;
    try {
      List<ImmichAsset> toAdd = [];
      for (int attempt = 0; attempt < _randomMaxAttempts; attempt++) {
        if (_epoch != myEpoch) return;
        final fetched = await repo.searchRandom(
          size: 20,
          imageOnly: skipVideos,
        );
        if (_epoch != myEpoch) return;
        final idsInDeck = state.assets.map((e) => e.id).toSet();
        final alreadyAdded = toAdd.map((e) => e.id).toSet();
        final filtered = fetched
            .where(
              (a) =>
                  !state.reviewedIds.contains(a.id) &&
                  !idsInDeck.contains(a.id) &&
                  !alreadyAdded.contains(a.id),
            )
            .toList();
        // skipVideos filtering already done server-side via imageOnly, but double-check
        final usable = skipVideos
            ? filtered.where((a) => !a.isVideo).toList()
            : filtered;
        toAdd.addAll(usable);
        if (toAdd.length >= need - existing) {
          toAdd = toAdd.take(need - existing).toList();
          break;
        }
        if (fetched.isEmpty) break;
      }
      if (_epoch != myEpoch) return;
      if (toAdd.isNotEmpty) {
        state = state.copyWith(
          assets: [...state.assets, ...toAdd],
          noCandidates: false,
        );
      } else if (state.assets.isEmpty) {
        // No candidates found after retries — distinct from generic error
        state = state.copyWith(noCandidates: true);
      }
    } on AppException catch (e) {
      await _handleApiError(e);
      if (_epoch != myEpoch) return;
      if (e.statusCode == 401 || e.statusCode == 428) return;
      state = state.copyWith(error: e.toString());
    } catch (e) {
      if (_epoch != myEpoch) return;
      state = state.copyWith(error: e.toString());
    }
  }

  int _fileSize(ImmichAsset a) => a.exifInfo?.fileSizeInByte ?? 0;

  Future<void> keepCurrent() async {
    if (state.assets.isEmpty) return;
    final asset = state.assets.first;
    final epoch = _epoch;
    // optimistic update (no persist yet)
    state = state.copyWith(
      assets: state.assets.sublist(1),
      history: [
        ...state.history,
        ReviewHistoryEntry(asset: asset, type: ReviewActionType.keep),
      ],
    );
    ref.read(statsProvider.notifier).incKept();
    Telemetry.countSwipe('keep');
    // persist after optimistic — rollback on failure to write? reviewed persist is local, assume success
    try {
      final sess = ref.read(sessionProvider).session;
      final newSet = {...state.reviewedIds, asset.id};
      state = state.copyWith(reviewedIds: newSet);
      if (sess != null) {
        await ref
            .read(secureStoreProvider)
            .addReviewed(sess.serverUrl, sess.userName, asset.id);
      }
    } catch (_) {}
    if (_epoch != epoch) return;
    unawaited(_fetchMore(need: 5, epoch: epoch));
  }

  Future<void> trashCurrent() async {
    if (state.assets.isEmpty) return;
    final asset = state.assets.first;
    final bytes = _fileSize(asset);
    final snapAssets = List<ImmichAsset>.from(state.assets);
    final snapHistory = List<ReviewHistoryEntry>.from(state.history);
    final snapReviewed = Set<String>.from(state.reviewedIds);
    final snapStats = ref.read(statsProvider);
    final epoch = _epoch;
    // optimistic
    state = state.copyWith(
      assets: state.assets.sublist(1),
      history: [
        ...state.history,
        ReviewHistoryEntry(
          asset: asset,
          type: ReviewActionType.trash,
          freedBytes: bytes,
        ),
      ],
    );
    ref.read(statsProvider.notifier).incTrashed(bytes: bytes);
    Telemetry.countSwipe('trash');
    try {
      await ref.read(assetRepositoryProvider).trash(asset.id);
      // persist reviewed only after successful trash
      final sess = ref.read(sessionProvider).session;
      final newSet = {...state.reviewedIds, asset.id};
      if (_epoch == epoch) state = state.copyWith(reviewedIds: newSet);
      if (sess != null) {
        await ref
            .read(secureStoreProvider)
            .addReviewed(sess.serverUrl, sess.userName, asset.id);
      }
    } on AppException catch (e) {
      await _handleApiError(e);
      if (_epoch == epoch) {
        state = state.copyWith(
          assets: snapAssets,
          history: snapHistory,
          reviewedIds: snapReviewed,
        );
        ref.read(statsProvider.notifier).state = snapStats;
      }
      if (e.statusCode == 401 || e.statusCode == 428) return;
      Telemetry.countError('trash_failed');
      rethrow;
    } catch (e) {
      if (_epoch == epoch) {
        state = state.copyWith(
          assets: snapAssets,
          history: snapHistory,
          reviewedIds: snapReviewed,
        );
        ref.read(statsProvider.notifier).state = snapStats;
      }
      Telemetry.countError('trash_failed');
      rethrow;
    }
    if (_epoch == epoch) unawaited(_fetchMore(need: 5, epoch: epoch));
  }

  Future<void> undo() async {
    if (state.history.isEmpty) return;
    Telemetry.countUndo();
    final last = state.history.last;
    final epoch = _epoch;
    state = state.copyWith(
      history: state.history.sublist(0, state.history.length - 1),
      assets: [last.asset, ...state.assets],
    );
    final newSet = Set<String>.from(state.reviewedIds)..remove(last.asset.id);
    state = state.copyWith(reviewedIds: newSet);
    final sess = ref.read(sessionProvider).session;
    if (sess != null) {
      try {
        await ref
            .read(secureStoreProvider)
            .writeReviewed(sess.serverUrl, sess.userName, newSet);
      } catch (_) {}
    }
    if (last.type == ReviewActionType.keep) {
      ref.read(statsProvider.notifier).decKept();
    } else {
      ref.read(statsProvider.notifier).decTrashed(bytes: last.freedBytes);
      try {
        await ref.read(assetRepositoryProvider).restore(last.asset.id);
        if (_epoch != epoch) return;
      } on AppException catch (e) {
        await _handleApiError(e);
      } catch (_) {}
    }
  }

  Future<void> toggleFavorite(String id) async {
    final idx = state.assets.indexWhere((a) => a.id == id);
    if (idx == -1) return;
    final asset = state.assets[idx];
    final next = !asset.isFavorite;
    asset.isFavorite = next;
    state = state.copyWith(assets: [...state.assets]);
    try {
      await ref.read(assetRepositoryProvider).setFavorite(id, next);
    } on AppException catch (e) {
      await _handleApiError(e);
      asset.isFavorite = !next;
      state = state.copyWith(assets: [...state.assets]);
      if (e.statusCode == 401 || e.statusCode == 428) return;
      rethrow;
    } catch (_) {
      asset.isFavorite = !next;
      state = state.copyWith(assets: [...state.assets]);
      rethrow;
    }
  }

  Future<void> addToAlbum(String albumId, String assetId) async {
    try {
      await Telemetry.traceAsync(
        'album.add',
        () => ref.read(albumRepositoryProvider).addToAlbum(albumId, assetId),
        attributes: {'album.id': albumId},
      );
      Telemetry.countAlbumAdd();
    } on AppException catch (e) {
      await _handleApiError(e);
      if (e.statusCode == 401 || e.statusCode == 428) return;
      Telemetry.countError('album_add_failed');
      rethrow;
    } catch (_) {
      Telemetry.countError('album_add_failed');
      rethrow;
    }
  }
}

void unawaited(Future<void> f) {}

final reviewProvider = StateNotifierProvider<ReviewNotifier, ReviewState>(
  (ref) => ReviewNotifier(ref),
);
