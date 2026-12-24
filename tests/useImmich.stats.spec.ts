import { createPinia, setActivePinia } from 'pinia'
import { vi } from 'vitest'
import type { Mock } from 'vitest'
import { useImmich } from '@/composables/useImmich'
import { useReviewedStore } from '@/stores/reviewed'
import type { ImmichAsset } from '@/types/immich'
import { seedAuthSession } from './helpers/seedAuth'

/**
 * Statistics overview tests: fetchStatsOverview() combines the unfiltered
 * whole-library total from POST /search/metadata with local review counters,
 * and counts only duplicate-bearing assets/groups from GET /search/duplicates.
 */
function makeAsset(id: string, duplicateId: string | undefined, taken: string): ImmichAsset {
  return {
    id,
    ownerId: 'owner',
    type: 'IMAGE',
    originalPath: `/lib/${id}.jpg`,
    originalFileName: `${id}.jpg`,
    fileCreatedAt: taken,
    fileModifiedAt: taken,
    localDateTime: taken,
    updatedAt: taken,
    isFavorite: false,
    isArchived: false,
    isTrashed: false,
    isOffline: false,
    hasMetadata: true,
    duplicateId,
  }
}

const DUPLICATES_PAYLOAD = [
  makeAsset('dup-a1', 'dup-1', '2024-06-01T10:00:00Z'),
  makeAsset('dup-a2', 'dup-1', '2024-06-01T10:01:00Z'),
  makeAsset('dup-a3', 'dup-1', '2024-06-01T10:02:00Z'),
  makeAsset('dup-b1', 'dup-2', '2023-01-15T08:00:00Z'),
  makeAsset('dup-b2', 'dup-2', '2023-01-15T08:00:05Z'),
  // Non-duplicate noise: must be ignored in cleanup stats.
  makeAsset('solo', undefined, '2022-03-03T00:00:00Z'),
]

let duplicatesFails = false
let metadataFails = false
let libraryTotal = 10

describe('useImmich stats overview', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    sessionStorage.clear()
    seedAuthSession('test-token', 'Alice', 'http://immich.example.com')
    duplicatesFails = false
    metadataFails = false
    libraryTotal = 10

    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, ..._rest: unknown[]) => {
      const url = typeof input === 'string' ? input : input.toString()

      if (url.includes('/api/auth/config')) {
        return new Response(JSON.stringify({ users: [], defaultServerUrl: null }), { status: 200 })
      }
      if (url.includes('/api/search/duplicates')) {
        if (duplicatesFails) {
          return new Response(JSON.stringify({ message: 'not found' }), { status: 404 })
        }
        return new Response(JSON.stringify(DUPLICATES_PAYLOAD), { status: 200 })
      }
      if (url.includes('/api/search/metadata')) {
        if (metadataFails) {
          return new Response(JSON.stringify({ message: 'search failed' }), { status: 500 })
        }
        return new Response(
          JSON.stringify({ assets: { items: [], total: libraryTotal, nextPage: null } }),
          { status: 200 },
        )
      }
      if (url.includes('/thumbnail')) {
        return new Response('', { status: 200 })
      }
      return new Response(JSON.stringify({}), { status: 200 })
    }))
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('returns library totals with local keep/delete/skip counters and cleanup group stats', async () => {
    const reviewed = useReviewedStore()
    // Library decisions: 2 keep, 1 delete, 1 skip (total 4 reviewed).
    reviewed.markReviewed('other-1', 'keep')
    reviewed.markReviewed('dup-a1', 'keep')
    reviewed.markReviewed('dup-b1', 'delete')
    reviewed.markReviewed('solo', 'skip')

    const immich = useImmich()
    const stats = await immich.fetchStatsOverview()

    expect(stats.library).toEqual({
      total: 10,
      reviewed: 4,
      kept: 2,
      deleted: 1,
      skipped: 1,
      remaining: 6,
    })
    // 5 duplicate assets in 2 groups; solo is ignored, only 2 duplicate assets reviewed.
    expect(stats.cleanup).toEqual({
      groups: 2,
      assets: 5,
      reviewed: 2,
      remaining: 3,
    })
  })

  it('issues an unfiltered metadata POST and a duplicates GET', async () => {
    const immich = useImmich()
    await immich.fetchStatsOverview()

    const fetchMock = fetch as unknown as Mock
    const metadataCall = fetchMock.mock.calls.find((call) =>
      String(call[0]).includes('/api/search/metadata'),
    ) as [string, RequestInit] | undefined
    expect(metadataCall).toBeTruthy()
    expect(metadataCall![0]).toBe('/api/search/metadata')
    expect(metadataCall![1].method).toBe('POST')
    expect(JSON.parse(metadataCall![1].body as string)).toEqual({ size: 1 })

    const duplicatesCall = fetchMock.mock.calls.find((call) =>
      String(call[0]).includes('/api/search/duplicates'),
    ) as [string, RequestInit] | undefined
    expect(duplicatesCall).toBeTruthy()
    expect(duplicatesCall![0]).toBe('/api/search/duplicates')
    expect(duplicatesCall![1]?.method ?? 'GET').toBe('GET')

    // Sessions live in an HttpOnly cookie; no Authorization header is attached.
    expect((metadataCall![1].headers as Record<string, string>).Authorization).toBeUndefined()
    expect((duplicatesCall![1]?.headers as Record<string, string>)?.Authorization).toBeUndefined()
  })

  it('returns zero cleanup stats when duplicates payload is not an array', async () => {
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.includes('/api/auth/config')) {
        return new Response(JSON.stringify({}), { status: 200 })
      }
      if (url.includes('/api/search/duplicates')) {
        return new Response(JSON.stringify({}), { status: 200 })
      }
      if (url.includes('/api/search/metadata')) {
        return new Response(
          JSON.stringify({ assets: { items: [], total: 3, nextPage: null } }),
          { status: 200 },
        )
      }
      return new Response(JSON.stringify({}), { status: 200 })
    }))

    const immich = useImmich()
    const stats = await immich.fetchStatsOverview()

    expect(stats.cleanup).toEqual({ groups: 0, assets: 0, reviewed: 0, remaining: 0 })
    expect(stats.library.remaining).toBe(3)
  })

  it('rejects when the metadata request fails', async () => {
    metadataFails = true
    const immich = useImmich()
    await expect(immich.fetchStatsOverview()).rejects.toThrow('search failed')
  })

  it('rejects when the duplicates request fails', async () => {
    duplicatesFails = true
    const immich = useImmich()
    await expect(immich.fetchStatsOverview()).rejects.toThrow('not found')
  })
})
