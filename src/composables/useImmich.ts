import { computed, ref, watch } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { useUiStore } from '@/stores/ui'
import { usePreferencesStore } from '@/stores/preferences'
import { useReviewedStore } from '@/stores/reviewed'
import { trackEvent } from '@/composables/useUmami'
import { recordSwipeAction, traceReviewAction } from '@/composables/useOtel'
import router from '@/router'
import type {
  ImmichAsset,
  ImmichAlbum,
  ImmichPerson,
  MetadataSearchRequest,
  MetadataSearchResponse,
} from '@/types/immich'

export interface LibraryStats {
  total: number
  reviewed: number
  kept: number
  deleted: number
  skipped: number
  remaining: number
}

export interface CleanupStats {
  groups: number
  assets: number
  reviewed: number
  remaining: number
}

export interface StatsOverview {
  library: LibraryStats
  cleanup: CleanupStats
}

export function useImmich() {
  const authStore = useAuthStore()
  const uiStore = useUiStore()
  const preferencesStore = usePreferencesStore()
  const reviewedStore = useReviewedStore()

  const currentAsset = ref<ImmichAsset | null>(null)
  const nextAsset = ref<ImmichAsset | null>(null)
  const pendingAssets = ref<ImmichAsset[]>([])
  const error = ref<string | null>(null)
  const SKIP_VIDEOS_BATCH_SIZE = 10
  const CHRONO_PAGE_SIZE = 50
  const RANDOM_BATCH_SIZE = 5
  const RANDOM_MAX_ATTEMPTS = 20

  const albumsCache = ref<ImmichAlbum[] | null>(null)
  const peopleCache = ref<ImmichPerson[] | null>(null)

  const chronologicalQueue = ref<ImmichAsset[]>([])
  const chronologicalPage = ref<number>(1)
  const chronologicalHasMore = ref(true)
  const isFetchingChronological = ref(false)

  // Scoped random-mode paging: when the active scope is not `library`,
  // /search/random cannot apply the filters reliably, so we page through
  // /search/metadata instead and pick a reviewable candidate client-side.
  const scopedRandomPage = ref<number>(1)
  const scopedRandomHasMore = ref(true)

  // Duplicates scope: /search/duplicates is unpaginated, so the filtered set
  // is fetched once per scope activation, grouped by duplicateId (members of
  // a group stay adjacent), and served from a client-side queue.
  const duplicatesAll = ref<ImmichAsset[]>([])
  const duplicatesQueue = ref<ImmichAsset[]>([])
  const duplicatesLoaded = ref(false)
  let duplicatesLoadPromise: Promise<void> | null = null

  // Review-progress: total reviewable assets in the active feed (from
  // /search/metadata `assets.total`), and a counter that re-fetches the total
  // periodically as the user reviews.
  const reviewTotal = ref<number | null>(null)
  const REVIEW_TOTAL_REFRESH_INTERVAL = 25
  let reviewActionCounter = 0

  type ReviewAction = {
    asset: ImmichAsset
    type: 'keep' | 'delete' | 'keepToAlbum' | 'skip'
    albumName?: string
  }

  const actionHistory = ref<ReviewAction[]>([])

  function isReviewable(asset: ImmichAsset): boolean {
    if (reviewedStore.isReviewed(asset.id)) return false
    if (uiStore.skipVideos && asset.type === 'VIDEO') return false
    return true
  }

  function resetReviewFlow() {
    chronologicalQueue.value = []
    chronologicalPage.value = 1
    chronologicalHasMore.value = true
    scopedRandomPage.value = 1
    scopedRandomHasMore.value = true
    duplicatesAll.value = []
    duplicatesQueue.value = []
    duplicatesLoaded.value = false
    duplicatesLoadPromise = null
    nextAsset.value = null
    pendingAssets.value = []
    actionHistory.value = []
  }

  watch(
    () => [authStore.immichServerUrl, authStore.currentUserName],
    () => {
      albumsCache.value = null
      peopleCache.value = null
      resetReviewFlow()
    }
  )

  // Generic Immich API request helper via Go backend
  async function apiRequest<T>(
    endpoint: string,
    options: RequestInit = {}
  ): Promise<T> {
    if (!authStore.isLoggedIn) {
      throw new Error('Not logged in')
    }

    const normalizedEndpoint = endpoint.startsWith('/') ? endpoint : `/${endpoint}`
    const url = `/api${normalizedEndpoint}`
    const headers: HeadersInit = {
      'Accept': 'application/json',
      ...authStore.authHeader,
      ...options.headers,
    }

    // Add Content-Type for requests with body
    if (options.body && typeof options.body === 'string') {
      (headers as Record<string, string>)['Content-Type'] = 'application/json'
    }

    const response = await fetch(url, {
      ...options,
      headers,
    })

    if (response.status === 401) {
      // The active session is dead: remove it and fall back to another
      // logged-in person when one remains.
      const remaining = authStore.removeActiveSession()
      if (remaining) {
        uiStore.toast(
          `Session expired — switched to ${authStore.currentUserName || 'another person'}`,
          'info'
        )
      } else {
        // Block the router guard from immediately re-attempting auto-login,
        // which would otherwise loop back into the same 401 state.
        authStore.autoLoginBlocked = true
        router.push('/login')
      }
      throw new Error('Session expired')
    }

    if (response.status === 428) {
      // Local account without an Immich API key yet: send the person to
      // Settings without touching the session (it is still valid).
      uiStore.toast('Set your Immich API key in Settings to continue', 'info')
      router.push('/settings')
      throw new Error('Immich API key required')
    }

    if (!response.ok) {
      const errorText = await response.text()
      let errorMessage: string
      try {
        const errorJson = JSON.parse(errorText)
        errorMessage = errorJson.message || errorJson.error || `API error: ${response.status}`
      } catch {
        errorMessage = `API error: ${response.status} - ${errorText}`
      }
      throw new Error(errorMessage)
    }

    // Handle empty
    const text = await response.text()
    if (!text) return {} as T
    return JSON.parse(text)
  }

  // Test connection (proxied through backend)
  async function testConnection(): Promise<boolean> {
    try {
      uiStore.setLoading(true, 'Testing connection...')
      await apiRequest('/users/me')
      return true
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Connection failed'
      return false
    } finally {
      uiStore.setLoading(false)
    }
  }

  // Fetch a random asset
  async function fetchRandomAsset(): Promise<ImmichAsset | null> {
    try {
      const size = uiStore.skipVideos ? SKIP_VIDEOS_BATCH_SIZE : RANDOM_BATCH_SIZE
      const body: { size: number; type?: 'IMAGE' } = { size }
      if (uiStore.skipVideos) {
        body.type = 'IMAGE'
      }

      for (let attempt = 0; attempt < RANDOM_MAX_ATTEMPTS; attempt++) {
        const assets = await apiRequest<ImmichAsset[]>('/search/random', {
          method: 'POST',
          body: JSON.stringify(body),
        })
        if (!assets || assets.length === 0) {
          continue
        }

        const candidate = assets.find(isReviewable)
        if (candidate) return candidate
      }

      throw new Error('No unreviewed assets found. Clear the reviewed cache to start over.')
    } catch (e) {
      console.error('Failed to fetch random asset:', e)
      throw e
    }
  }

  // Build the metadata-search filter fields for the active scope. Isolated in
  // one place so a rename of Immich's filter fields is a one-line change.
  function buildSearchFilters(): MetadataSearchRequest {
    const filters: MetadataSearchRequest = {}
    const scope = preferencesStore.scope
    if (scope.kind === 'album') {
      filters.albumId = scope.albumId
    } else if (scope.kind === 'dateRange') {
      filters.takenAfter = scope.from
      filters.takenBefore = scope.to
    } else if (scope.kind === 'favorites') {
      filters.isFavorite = true
    } else if (scope.kind === 'location') {
      const country = scope.country?.trim()
      const city = scope.city?.trim()
      const state = scope.state?.trim()
      if (country) filters.country = country
      if (city) filters.city = city
      if (state) filters.state = state
    } else if (scope.kind === 'camera') {
      const make = scope.make?.trim()
      const model = scope.model?.trim()
      if (make) filters.make = make
      if (model) filters.model = model
    }
    const personId = preferencesStore.selectedPersonId
    if (personId) {
      filters.personIds = [personId]
    }
    return filters
  }

  async function fetchChronologicalBatch(): Promise<{ items: ImmichAsset[]; hasMore: boolean }> {
    const order = preferencesStore.reviewOrder === 'chronological-desc' ? 'desc' : 'asc'
    const body: MetadataSearchRequest = {
      order,
      page: chronologicalPage.value,
      size: CHRONO_PAGE_SIZE,
      ...buildSearchFilters(),
    }
    if (uiStore.skipVideos) {
      body.type = 'IMAGE'
    }

    const response = await apiRequest<MetadataSearchResponse>('/search/metadata', {
      method: 'POST',
      body: JSON.stringify(body),
    })

    const items = response?.assets?.items ?? []
    const hasMore = response?.assets?.nextPage != null

    return { items, hasMore }
  }

  // Random-mode fallback for scoped feeds: page through /search/metadata and
  // pick the first reviewable candidate, re-paging when candidates are
  // already reviewed or filtered out.
  async function fetchScopedRandomAsset(): Promise<ImmichAsset | null> {
    while (scopedRandomHasMore.value) {
      const body: MetadataSearchRequest = {
        order: 'asc',
        page: scopedRandomPage.value,
        size: CHRONO_PAGE_SIZE,
        ...buildSearchFilters(),
      }
      if (uiStore.skipVideos) {
        body.type = 'IMAGE'
      }

      const response = await apiRequest<MetadataSearchResponse>('/search/metadata', {
        method: 'POST',
        body: JSON.stringify(body),
      })

      const items = response?.assets?.items ?? []
      scopedRandomHasMore.value = response?.assets?.nextPage != null
      scopedRandomPage.value += 1

      const candidate = items.find(isReviewable)
      if (candidate) return candidate
    }

    return null
  }

  // Duplicates feed: fetch once, filter reviewable + grouped assets, order
  // groups by their oldest member so sessions are deterministic. Assets
  // without a duplicateId are noise and dropped.
  function duplicatesGroupTime(group: ImmichAsset[]): number {
    const raw = group[0]?.localDateTime
    const parsed = raw ? Date.parse(raw) : NaN
    return Number.isNaN(parsed) ? Number.MAX_SAFE_INTEGER : parsed
  }

  async function ensureDuplicatesLoaded(): Promise<void> {
    if (duplicatesLoaded.value) return
    if (duplicatesLoadPromise) return duplicatesLoadPromise
    duplicatesLoadPromise = (async () => {
      const assets = await apiRequest<ImmichAsset[]>('/search/duplicates')
      const usable = (assets ?? []).filter((asset) => asset.duplicateId && isReviewable(asset))
      const groups = new Map<string, ImmichAsset[]>()
      for (const asset of usable) {
        const key = asset.duplicateId as string
        const group = groups.get(key)
        if (group) group.push(asset)
        else groups.set(key, [asset])
      }
      const ordered = Array.from(groups.values())
        .sort((g1, g2) => duplicatesGroupTime(g1) - duplicatesGroupTime(g2))
        .flat()
      duplicatesAll.value = ordered
      duplicatesQueue.value = [...ordered]
      duplicatesLoaded.value = true
    })().finally(() => {
      duplicatesLoadPromise = null
    })
    return duplicatesLoadPromise
  }

  async function fetchNextDuplicatesAsset(): Promise<ImmichAsset | null> {
    await ensureDuplicatesLoaded()
    while (duplicatesQueue.value.length > 0) {
      const candidate = duplicatesQueue.value.shift()
      // Re-check at serve time: undo may have unmarked assets mid-session.
      if (candidate && !reviewedStore.isReviewed(candidate.id)) return candidate
    }
    return null
  }

  // Fetch the total number of reviewable assets in the active feed. The
  // `total` from /search/metadata reflects the current filters (scope, person,
  // skip-videos, order), so it matches what the user is actually reviewing.
  async function fetchReviewTotal(): Promise<void> {
    try {
      // Duplicates scope: the endpoint is unpaginated, so the total is the
      // number of not-yet-reviewed assets in the fetched duplicate set.
      if (preferencesStore.scope.kind === 'duplicates') {
        await ensureDuplicatesLoaded()
        reviewTotal.value = duplicatesAll.value.filter(
          (asset) => !reviewedStore.isReviewed(asset.id)
        ).length
        return
      }

      const body: MetadataSearchRequest = {
        size: 1,
        ...buildSearchFilters(),
      }
      if (uiStore.skipVideos) {
        body.type = 'IMAGE'
      }

      const response = await apiRequest<MetadataSearchResponse>('/search/metadata', {
        method: 'POST',
        body: JSON.stringify(body),
      })

      const total = response?.assets?.total
      reviewTotal.value = typeof total === 'number' ? total : null
    } catch (e) {
      // Non-fatal: progress is hidden when the total is unknown.
      console.error('Failed to fetch review total:', e)
    }
  }

  // Statistics page overview: whole-library total (unfiltered, independent of
  // the active review scope) plus local review counters, and duplicates-scope
  // group/asset counts with how many duplicate assets are already reviewed.
  async function fetchStatsOverview(): Promise<StatsOverview> {
    const [metadataResponse, duplicatesResponse] = await Promise.all([
      apiRequest<MetadataSearchResponse>('/search/metadata', {
        method: 'POST',
        body: JSON.stringify({ size: 1 }),
      }),
      apiRequest<ImmichAsset[] | Record<string, never>>('/search/duplicates'),
    ])

    const total =
      metadataResponse?.assets?.total ??
      metadataResponse?.assets?.items?.length ??
      0
    const reviewed = reviewedStore.reviewedCount
    const kept = reviewedStore.keptCount
    const deleted = reviewedStore.deletedCount
    const skipped = reviewedStore.skippedCount

    const duplicateAssets = Array.isArray(duplicatesResponse)
      ? duplicatesResponse.filter((asset) => Boolean(asset.duplicateId))
      : []
    const groupIds = new Set<string>()
    let cleanupReviewed = 0
    for (const asset of duplicateAssets) {
      groupIds.add(asset.duplicateId as string)
      if (reviewedStore.isReviewed(asset.id)) cleanupReviewed += 1
    }

    return {
      library: {
        total,
        reviewed,
        kept,
        deleted,
        skipped,
        remaining: Math.max(0, total - reviewed),
      },
      cleanup: {
        groups: groupIds.size,
        assets: duplicateAssets.length,
        reviewed: cleanupReviewed,
        remaining: Math.max(0, duplicateAssets.length - cleanupReviewed),
      },
    }
  }

  // Tracks review actions and periodically refreshes the review total.
  function trackReviewAction(): void {
    reviewActionCounter += 1
    if (reviewActionCounter % REVIEW_TOTAL_REFRESH_INTERVAL === 0) {
      fetchReviewTotal()
    }
  }

  // Fans out a review action to Umami (custom event) + OTel (counter + span).
  // All no-ops when the respective integration is disabled, so review
  // behavior is unchanged when observability is off.
  function trackObservabilityAction(
    action: 'keep' | 'delete' | 'undo' | 'album_added' | 'skip',
    opts: { actionType?: string; albumName?: string } = {}
  ): void {
    const asset = currentAsset.value
    const assetType = asset?.type
    const personFiltered = preferencesStore.selectedPersonId !== null

    // Umami event
    const umamiEvent =
      action === 'keep' ? 'swipe.keep'
      : action === 'delete' ? 'swipe.delete'
      : action === 'undo' ? 'swipe.undo'
      : action === 'skip' ? 'swipe.skip'
      : 'swipe.album_add'
    trackEvent(umamiEvent, {
      assetId: asset?.id,
      assetType,
      ...(opts.actionType ? { actionType: opts.actionType } : {}),
      ...(opts.albumName ? { albumName: opts.albumName } : {}),
    })

    // OTel counter + span
    const counterName =
      action === 'keep' ? 'kept'
      : action === 'delete' ? 'deleted'
      : action === 'undo' ? 'undo'
      : action === 'skip' ? 'skipped'
      : 'album_added'
    recordSwipeAction(counterName, { assetType, personFiltered, albumName: opts.albumName })
    traceReviewAction(opts.actionType ?? action, { assetType, personFiltered, albumName: opts.albumName })
  }

  async function fetchNextChronologicalAsset(): Promise<ImmichAsset | null> {    while (chronologicalQueue.value.length === 0 && chronologicalHasMore.value) {
      await loadChronologicalBatch()
    }

    if (chronologicalQueue.value.length === 0) {
      return null
    }

    return chronologicalQueue.value.shift() || null
  }

  async function loadChronologicalBatch(): Promise<void> {
    if (isFetchingChronological.value || !chronologicalHasMore.value) return
    isFetchingChronological.value = true

    try {
      const batch = await fetchChronologicalBatch()
      chronologicalHasMore.value = batch.hasMore
      if (batch.hasMore) {
        chronologicalPage.value += 1
      }

      const filtered = batch.items.filter(isReviewable)
      chronologicalQueue.value.push(...filtered)
    } catch (e) {
      console.error('Failed to fetch chronological assets:', e)
      chronologicalHasMore.value = false
      error.value = e instanceof Error ? e.message : 'Failed to load chronological assets'
    } finally {
      isFetchingChronological.value = false
    }
  }

  async function fetchNextAsset(): Promise<ImmichAsset | null> {
    while (pendingAssets.value.length > 0) {
      const pending = pendingAssets.value.shift()
      if (pending && !reviewedStore.isReviewed(pending.id)) {
        return pending
      }
    }
    if (preferencesStore.scope.kind === 'duplicates') {
      return fetchNextDuplicatesAsset()
    }
    if (preferencesStore.reviewOrder !== 'random') {
      return fetchNextChronologicalAsset()
    }
    const hasActiveFilter =
      preferencesStore.scope.kind !== 'library' || preferencesStore.selectedPersonId != null
    if (hasActiveFilter) {
      return fetchScopedRandomAsset()
    }
    return fetchRandomAsset()
  }

  // Load initial and preload next
  async function loadInitialAsset(resetFlow: boolean = true): Promise<void> {
    try {
      uiStore.setLoading(true, 'Loading photo...')
      error.value = null

      if (resetFlow) {
        resetReviewFlow()
      }
      // Refresh the review-progress total whenever the feed (re)loads. Fired
      // before the asset fetch so a failing/empty feed still refreshes it.
      fetchReviewTotal()
      currentAsset.value = await fetchNextAsset()

      if (currentAsset.value) {
        preloadNextAsset()
      } else {
        if (preferencesStore.reviewOrder !== 'random') {
          error.value = uiStore.skipVideos
            ? 'No photos found in chronological mode after skipping videos.'
            : 'No photos found in chronological mode.'
        } else {
          error.value = uiStore.skipVideos
            ? 'No photos were found after skipping videos. Try turning off Skip Videos mode.'
            : 'No photos found in your library'
        }
      }
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Failed to load photo'
    } finally {
      uiStore.setLoading(false)
    }
  }

  // Preload next
  async function preloadNextAsset(): Promise<void> {
    try {
      nextAsset.value = await fetchNextAsset()

      if (nextAsset.value) {
        const url = getAssetThumbnailUrl(nextAsset.value.id, 'preview')
        if (!url) return
        fetch(url, {
          headers: authStore.authHeader,
        }).catch(() => {})
      }
    } catch (e) {
      console.error('Failed to preload next asset:', e)
    }
  }

  // Re-useable helper to show an asset and ensure we have a sensible "next" lined up
  function setCurrentAssetWithFallback(asset: ImmichAsset, resumeAsset: ImmichAsset | null): void {
    currentAsset.value = asset

    if (resumeAsset && resumeAsset.id !== asset.id) {
      nextAsset.value = resumeAsset
    } else if (!nextAsset.value) {
      preloadNextAsset()
    }
  }

  function enqueuePendingAsset(asset: ImmichAsset | null): void {
    if (!asset || reviewedStore.isReviewed(asset.id)) return
    pendingAssets.value = [
      asset,
      ...pendingAssets.value.filter((item) => item.id !== asset.id),
    ]
  }

  // Move to the next asset
  function moveToNextAsset(): void {
    if (nextAsset.value) {
      currentAsset.value = nextAsset.value
      nextAsset.value = null
      preloadNextAsset()
    } else {
      loadInitialAsset(false)
    }
  }

  // Get asset thumbnail URL (served through Go backend proxy)
  function getAssetThumbnailUrl(assetId: string, size: 'thumbnail' | 'preview' = 'preview'): string {
    return `/api/assets/${assetId}/thumbnail?size=${size}`
  }

  function getAssetOriginalUrl(assetId: string): string {
    return `/api/assets/${assetId}/original`
  }

  // Get auth headers for image/video requests (through Go backend)
  function getAuthHeaders(): Record<string, string> {
    return authStore.authHeader
  }

  async function fetchAlbums(force: boolean = false): Promise<ImmichAlbum[]> {
    if (albumsCache.value && !force) {
      return albumsCache.value
    }

    // Fetch owned + shared albums
    const [ownedAlbums, sharedAlbums] = await Promise.all([
      apiRequest<ImmichAlbum[]>('/albums'),
      apiRequest<ImmichAlbum[]>('/albums?isShared=true'),
    ])

    // Merge & deduplicate (by id)
    const albumMap = new Map<string, ImmichAlbum>()
    for (const album of ownedAlbums) {
      albumMap.set(album.id, album)
    }
    for (const album of sharedAlbums) {
      if (!albumMap.has(album.id)) {
        albumMap.set(album.id, album)
      }
    }

    const albums = Array.from(albumMap.values())
    albumsCache.value = albums
    return albums
  }

  // Fetch the person list once per session and cache it (mirrors albumsCache).
  async function fetchPeople(force: boolean = false): Promise<ImmichPerson[]> {
    if (peopleCache.value && !force) {
      return peopleCache.value
    }
    const people = await apiRequest<ImmichPerson[]>('/people')
    peopleCache.value = people
    return people
  }

  // Person thumbnail URL (served through the Go backend proxy). Callers must
  // fall back gracefully — faces may be unrecognized and thumbnails unavailable.
  function getPersonThumbnailUrl(personId: string): string {
    return `/api/people/${personId}/thumbnail?size=preview`
  }

  async function addAssetToAlbum(albumId: string, assetId: string): Promise<void> {
    await apiRequest(`/albums/${albumId}/assets`, {
      method: 'PUT',
      body: JSON.stringify({
        ids: [assetId],
      }),
    })
  }

  // Delete asset (move to trash)
  async function deleteAsset(assetId: string, force: boolean = false): Promise<boolean> {
    try {
      await apiRequest('/assets', {
        method: 'DELETE',
        body: JSON.stringify({
          ids: [assetId],
          force,
        }),
      })
      return true
    } catch (e) {
      console.error('Failed to delete asset:', e)
      error.value = e instanceof Error ? e.message : 'Failed to delete photo'
      return false
    }
  }

  // Restore asset from trash
  async function restoreAsset(assetId: string): Promise<boolean> {
    try {
      await apiRequest('/trash/restore/assets', {
        method: 'POST',
        body: JSON.stringify({
          ids: [assetId],
        }),
      })
      return true
    } catch (e) {
      console.error('Failed to restore asset:', e)
      error.value = e instanceof Error ? e.message : 'Failed to restore photo'
      return false
    }
  }

  // Keep
  async function keepPhoto(): Promise<void> {
    if (!currentAsset.value) return
    const assetToKeep = currentAsset.value
    actionHistory.value.push({ asset: assetToKeep, type: 'keep' })
    reviewedStore.markReviewed(assetToKeep.id, 'keep')
    uiStore.incrementKept()
    trackReviewAction()
    trackObservabilityAction('keep')
    uiStore.toast('Photo kept ✓', 'success', 1500)
    moveToNextAsset()
  }

  async function keepPhotoToAlbum(album: ImmichAlbum): Promise<void> {
    if (!currentAsset.value) return

    const assetToKeep = currentAsset.value
    try {
      await addAssetToAlbum(album.id, assetToKeep.id)
      preferencesStore.setLastUsedAlbumId(album.id)
      actionHistory.value.push({
        asset: assetToKeep,
        type: 'keepToAlbum',
        albumName: album.albumName,
      })
      reviewedStore.markReviewed(assetToKeep.id, 'keep')
      uiStore.incrementKept()
      trackReviewAction()
      trackObservabilityAction('album_added', { albumName: album.albumName })
      uiStore.toast(`Added to ${album.albumName}`, 'success', 1800)
      moveToNextAsset()
    } catch (e) {
      console.error('Failed to add asset to album:', e)
      uiStore.toast('Failed to add to album', 'error')
    }
  }

  async function toggleFavorite(): Promise<void> {
    if (!currentAsset.value) return

    const assetToUpdate = currentAsset.value
    const nextFavorite = !assetToUpdate.isFavorite

    try {
      const updatedAsset = { ...assetToUpdate, isFavorite: nextFavorite }

      await apiRequest(`/assets/${assetToUpdate.id}`, {
        method: 'PUT',
        body: JSON.stringify({ isFavorite: nextFavorite }),
      })

      currentAsset.value = updatedAsset

      if (nextFavorite) {
        actionHistory.value.push({ asset: updatedAsset, type: 'keep' })
        reviewedStore.markReviewed(updatedAsset.id, 'keep')
        uiStore.incrementKept()
        trackReviewAction()
        trackObservabilityAction('keep')
        uiStore.toast('Favorited ✓', 'success', 1500)
        moveToNextAsset()
      } else {
        uiStore.toast('Removed from favorites', 'info', 1500)
      }
    } catch (e) {
      console.error('Failed to update favorite:', e)
      uiStore.toast('Failed to update favorite', 'error')
    }
  }

  // Skip: mark reviewed without any Immich write (stats-neutral, local-only)
  function skipPhoto(): void {
    if (!currentAsset.value) return
    const assetToSkip = currentAsset.value
    actionHistory.value.push({ asset: assetToSkip, type: 'skip' })
    reviewedStore.markReviewed(assetToSkip.id, 'skip')
    trackReviewAction()
    trackObservabilityAction('skip')
    uiStore.toast("Skipped — won't show again", 'info', 1500)
    moveToNextAsset()
  }

  // Delete
  async function deletePhoto(): Promise<void> {
    if (!currentAsset.value) return

    const assetToDelete = currentAsset.value
    const success = await deleteAsset(assetToDelete.id)

    if (success) {
      actionHistory.value.push({ asset: assetToDelete, type: 'delete' })
      reviewedStore.markReviewed(assetToDelete.id, 'delete')
      uiStore.incrementDeleted()
      trackReviewAction()
      trackObservabilityAction('delete')
      uiStore.toast('Photo deleted', 'info', 1500)
      moveToNextAsset()
    } else {
      uiStore.toast('Failed to delete photo', 'error')
    }
  }

  // Undo last action (keep/delete/album)
  async function undoLastAction(): Promise<void> {
    const lastAction = actionHistory.value.pop()
    if (!lastAction) {
      uiStore.toast('Nothing to undo', 'info', 1500)
      return
    }

    trackObservabilityAction('undo', { actionType: lastAction.type })

    const assetToResumeAfterUndo = currentAsset.value
    const preloadedAfterResume = nextAsset.value

    if (lastAction.type === 'delete') {
      const success = await restoreAsset(lastAction.asset.id)
      if (!success) {
        actionHistory.value.push(lastAction)
        uiStore.toast('Failed to restore photo', 'error')
        return
      }

      reviewedStore.unmarkReviewed(lastAction.asset.id)
      uiStore.decrementDeleted()
      uiStore.toast(`${lastAction.asset.originalFileName} was restored`, 'success', 2500)
      if (preloadedAfterResume?.id !== assetToResumeAfterUndo?.id) {
        enqueuePendingAsset(preloadedAfterResume)
      }
      setCurrentAssetWithFallback(lastAction.asset, assetToResumeAfterUndo)
      return
    }

    // Skip undo is purely local: no server call, no counter change.
    if (lastAction.type === 'skip') {
      reviewedStore.unmarkReviewed(lastAction.asset.id)
      uiStore.toast('Back to previous photo', 'info', 1500)
      if (preloadedAfterResume?.id !== assetToResumeAfterUndo?.id) {
        enqueuePendingAsset(preloadedAfterResume)
      }
      setCurrentAssetWithFallback(lastAction.asset, assetToResumeAfterUndo)
      return
    }

    reviewedStore.unmarkReviewed(lastAction.asset.id)
    uiStore.decrementKept()
    if (lastAction.type === 'keepToAlbum' && lastAction.albumName) {
      uiStore.toast(`Back to photo (in ${lastAction.albumName})`, 'info', 2000)
    } else {
      uiStore.toast('Back to previous photo', 'info', 1500)
    }
    if (preloadedAfterResume?.id !== assetToResumeAfterUndo?.id) {
      enqueuePendingAsset(preloadedAfterResume)
    }
    setCurrentAssetWithFallback(lastAction.asset, assetToResumeAfterUndo)
  }

  const canUndo = computed(() => actionHistory.value.length > 0)

  return {
    currentAsset,
    nextAsset,
    error,
    reviewTotal,
    fetchStatsOverview,
    testConnection,
    loadInitialAsset,
    keepPhoto,
    keepPhotoToAlbum,
    toggleFavorite,
    deletePhoto,
    skipPhoto,
    undoLastAction,
    canUndo,
    getAssetThumbnailUrl,
    getAssetOriginalUrl,
    getAuthHeaders,
    fetchAlbums,
    fetchPeople,
    getPersonThumbnailUrl,
    addAssetToAlbum,
  }
}
