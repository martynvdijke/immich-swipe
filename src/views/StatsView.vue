<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { useUiStore } from '@/stores/ui'
import { useImmich, type StatsOverview } from '@/composables/useImmich'

const uiStore = useUiStore()
const { fetchStatsOverview } = useImmich()

const stats = ref<StatsOverview | null>(null)
const loading = ref(true)
const refreshing = ref(false)
const error = ref('')
const lastUpdated = ref<Date | null>(null)
let unmounted = false

const library = computed(
  () =>
    stats.value?.library ?? {
      total: 0,
      reviewed: 0,
      kept: 0,
      deleted: 0,
      skipped: 0,
      remaining: 0,
    }
)

const cleanup = computed(
  () =>
    stats.value?.cleanup ?? {
      groups: 0,
      assets: 0,
      reviewed: 0,
      remaining: 0,
    }
)

function formatCount(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0'
  return String(Math.round(value))
}

function progressPercent(done: number, total: number): number {
  if (!Number.isFinite(done) || !Number.isFinite(total) || total <= 0) return 0
  const percent = Math.round((done / total) * 100)
  return Math.min(100, Math.max(0, percent))
}

const libraryPercent = computed(() => progressPercent(library.value.reviewed, library.value.total))
const cleanupPercent = computed(() => progressPercent(cleanup.value.reviewed, cleanup.value.assets))

const updatedLabel = computed(() =>
  lastUpdated.value
    ? lastUpdated.value.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    : ''
)

async function loadStats(isRefresh = false): Promise<void> {
  error.value = ''
  if (isRefresh) refreshing.value = true
  else loading.value = true
  try {
    const result = await fetchStatsOverview()
    if (unmounted) return
    stats.value = result
    lastUpdated.value = new Date()
  } catch (e: unknown) {
    if (unmounted) return
    error.value = e instanceof Error ? e.message : 'Something went wrong while loading statistics.'
  } finally {
    if (!unmounted) {
      loading.value = false
      refreshing.value = false
    }
  }
}

onMounted(() => {
  void loadStats()
})

onBeforeUnmount(() => {
  unmounted = true
})

// ── Presentation helpers ─────────────────────────────────────────────────
type TileTone = 'indigo' | 'blue' | 'cyan' | 'green' | 'red' | 'amber' | 'purple'

interface StatTile {
  label: string
  value: number
  testid: string
  tone: TileTone
  icon: string[]
}

const ICONS = {
  database: [
    'M4 7v10c0 2.21 3.582 4 8 4s8-1.79 8-4V7M4 7c0 2.21 3.582 4 8 4s8-1.79 8-4M4 7c0-2.21 3.582-4 8-4s8 1.79 8 4m0 5c0 2.21-3.582 4-8 4s-8-1.79-8-4',
  ],
  eye: [
    'M15 12a3 3 0 11-6 0 3 3 0 016 0z',
    'M2.458 12C3.732 7.943 7.523 5 12 5c4.478 0 8.268 2.943 9.542 7-1.274 4.057-5.064 7-9.542 7-4.477 0-8.268-2.943-9.542-7z',
  ],
  clock: ['M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z'],
  check: ['M5 13l4 4L19 7'],
  trash: [
    'M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16',
  ],
  skip: ['M13 5l7 7-7 7M5 5l7 7-7 7'],
  layers: [
    'M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 012-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10',
  ],
  copy: [
    'M8 16H6a2 2 0 01-2-2V6a2 2 0 012-2h8a2 2 0 012 2v2m-6 12h8a2 2 0 002-2v-8a2 2 0 00-2-2h-8a2 2 0 00-2 2v8a2 2 0 002 2z',
  ],
  checkCircle: ['M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z'],
}

const TONE_VALUE: Record<TileTone, { dark: string; light: string }> = {
  indigo: { dark: 'text-indigo-300', light: 'text-indigo-700' },
  blue: { dark: 'text-blue-300', light: 'text-blue-700' },
  cyan: { dark: 'text-cyan-300', light: 'text-cyan-700' },
  green: { dark: 'text-green-400', light: 'text-green-700' },
  red: { dark: 'text-red-400', light: 'text-red-700' },
  amber: { dark: 'text-amber-300', light: 'text-amber-700' },
  purple: { dark: 'text-purple-300', light: 'text-purple-700' },
}

const TONE_CHIP: Record<TileTone, { dark: string; light: string }> = {
  indigo: { dark: 'bg-indigo-500/15 text-indigo-300', light: 'bg-indigo-100 text-indigo-700' },
  blue: { dark: 'bg-blue-500/15 text-blue-300', light: 'bg-blue-100 text-blue-700' },
  cyan: { dark: 'bg-cyan-500/15 text-cyan-300', light: 'bg-cyan-100 text-cyan-700' },
  green: { dark: 'bg-green-500/15 text-green-400', light: 'bg-green-100 text-green-700' },
  red: { dark: 'bg-red-500/15 text-red-400', light: 'bg-red-100 text-red-700' },
  amber: { dark: 'bg-amber-500/15 text-amber-300', light: 'bg-amber-100 text-amber-700' },
  purple: { dark: 'bg-purple-500/15 text-purple-300', light: 'bg-purple-100 text-purple-700' },
}

function toneValueClass(tone: TileTone): string {
  return uiStore.isDarkMode ? TONE_VALUE[tone].dark : TONE_VALUE[tone].light
}

function toneChipClass(tone: TileTone): string {
  return uiStore.isDarkMode ? TONE_CHIP[tone].dark : TONE_CHIP[tone].light
}

const libraryTiles = computed<StatTile[]>(() => {
  const s = library.value
  return [
    { label: 'Total assets', value: s.total, testid: 'stats-library-total', tone: 'indigo', icon: ICONS.database },
    { label: 'Reviewed', value: s.reviewed, testid: 'stats-library-reviewed', tone: 'blue', icon: ICONS.eye },
    { label: 'Remaining', value: s.remaining, testid: 'stats-library-remaining', tone: 'cyan', icon: ICONS.clock },
    { label: 'Kept', value: s.kept, testid: 'stats-library-kept', tone: 'green', icon: ICONS.check },
    { label: 'Deleted', value: s.deleted, testid: 'stats-library-deleted', tone: 'red', icon: ICONS.trash },
    { label: 'Skipped', value: s.skipped, testid: 'stats-library-skipped', tone: 'amber', icon: ICONS.skip },
  ]
})

const cleanupTiles = computed<StatTile[]>(() => {
  const s = cleanup.value
  return [
    { label: 'Duplicate groups', value: s.groups, testid: 'stats-cleanup-groups', tone: 'purple', icon: ICONS.layers },
    { label: 'Duplicate assets', value: s.assets, testid: 'stats-cleanup-assets', tone: 'indigo', icon: ICONS.copy },
    { label: 'Reviewed duplicates', value: s.reviewed, testid: 'stats-cleanup-reviewed', tone: 'blue', icon: ICONS.checkCircle },
    { label: 'Remaining duplicates', value: s.remaining, testid: 'stats-cleanup-remaining', tone: 'cyan', icon: ICONS.clock },
  ]
})

const cardClass = computed(() =>
  uiStore.isDarkMode ? 'bg-gray-900 border-gray-800' : 'bg-white border-gray-200'
)
const titleClass = computed(() => (uiStore.isDarkMode ? 'text-white' : 'text-gray-900'))
const mutedTextClass = computed(() => (uiStore.isDarkMode ? 'text-gray-400' : 'text-gray-500'))
const bodyTextClass = computed(() => (uiStore.isDarkMode ? 'text-gray-300' : 'text-gray-600'))
const tileClass = computed(() =>
  uiStore.isDarkMode ? 'bg-gray-800/50 border-gray-800' : 'bg-gray-50 border-gray-200'
)
const secondaryButtonClass = computed(() =>
  uiStore.isDarkMode
    ? 'border-gray-700 text-gray-200 hover:bg-gray-800 focus-visible:ring-offset-gray-900'
    : 'border-gray-300 text-gray-700 hover:bg-gray-100 focus-visible:ring-offset-white'
)
</script>

<template>
  <main data-testid="stats-view" class="max-w-3xl mx-auto px-4 py-6">
    <RouterLink
      to="/"
      class="inline-flex items-center gap-1.5 mb-3 text-sm font-medium rounded-lg focus:outline-none focus-visible:ring-2 focus-visible:ring-indigo-500 focus-visible:ring-offset-2"
      :class="uiStore.isDarkMode
        ? 'text-gray-300 hover:text-white focus-visible:ring-offset-gray-900'
        : 'text-gray-600 hover:text-gray-900 focus-visible:ring-offset-white'"
    >
      <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
        <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 19l-7-7 7-7" />
      </svg>
      Back to review
    </RouterLink>

    <div class="mb-5 flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0">
        <h1 class="text-2xl font-bold" :class="titleClass">Statistics</h1>
        <p class="mt-1 text-sm" :class="mutedTextClass">
          Library review and duplicate cleanup at a glance.
        </p>
        <p v-if="lastUpdated" class="mt-0.5 text-xs tabular-nums" :class="mutedTextClass">
          Updated at {{ updatedLabel }}
        </p>
      </div>
      <button
        type="button"
        data-testid="stats-refresh"
        class="inline-flex shrink-0 items-center gap-2 rounded-full border px-4 py-2 text-sm font-medium transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-indigo-500 focus-visible:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-50"
        :class="secondaryButtonClass"
        :disabled="loading || refreshing"
        :aria-busy="loading || refreshing"
        aria-label="Refresh statistics"
        title="Refresh statistics"
        @click="loadStats(true)"
      >
        <svg
          class="h-4 w-4"
          :class="{ 'animate-spin': loading || refreshing }"
          fill="none"
          stroke="currentColor"
          viewBox="0 0 24 24"
          aria-hidden="true"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
          />
        </svg>
        {{ refreshing ? 'Refreshing…' : 'Refresh' }}
      </button>
    </div>

    <!-- Loading (first load) -->
    <div
      v-if="loading && !stats"
      data-testid="stats-loading"
      role="status"
      aria-live="polite"
      class="flex flex-col items-center justify-center gap-3 rounded-2xl border p-10 shadow-lg"
      :class="cardClass"
    >
      <svg class="h-6 w-6 animate-spin text-indigo-500" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4" />
        <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v4a4 4 0 00-4 4H4z" />
      </svg>
      <p class="text-sm" :class="mutedTextClass">Loading statistics…</p>
    </div>

    <!-- Error (no data yet) -->
    <div
      v-else-if="error && !stats"
      data-testid="stats-error"
      role="alert"
      class="rounded-2xl border p-6 shadow-lg"
      :class="cardClass"
    >
      <div class="flex items-start gap-3">
        <span
          class="flex h-9 w-9 shrink-0 items-center justify-center rounded-full"
          :class="uiStore.isDarkMode ? 'bg-red-500/15 text-red-400' : 'bg-red-100 text-red-700'"
          aria-hidden="true"
        >
          <svg class="h-5 w-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path
              stroke-linecap="round"
              stroke-linejoin="round"
              stroke-width="2"
              d="M12 9v2m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z"
            />
          </svg>
        </span>
        <div class="min-w-0 flex-1">
          <h2 class="text-base font-semibold" :class="titleClass">Couldn't load statistics</h2>
          <p class="mt-1 text-sm" :class="mutedTextClass">
            {{ error || 'Something went wrong while loading statistics.' }}
          </p>
          <button
            type="button"
            class="mt-4 inline-flex items-center gap-1.5 rounded-full border px-4 py-2 text-sm font-medium transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-indigo-500 focus-visible:ring-offset-2"
            :class="secondaryButtonClass"
            @click="loadStats()"
          >
            <svg class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                stroke-width="2"
                d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
              />
            </svg>
            Try again
          </button>
        </div>
      </div>
    </div>

    <template v-else>
      <!-- Refresh failure with previously loaded data -->
      <div
        v-if="error"
        data-testid="stats-error"
        role="alert"
        class="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-2xl border px-4 py-3"
        :class="uiStore.isDarkMode ? 'bg-red-950/40 border-red-900' : 'bg-red-50 border-red-200'"
      >
        <p class="text-sm" :class="uiStore.isDarkMode ? 'text-red-200' : 'text-red-800'">
          Couldn't refresh statistics. {{ error }}
        </p>
        <button
          type="button"
          class="rounded-full border px-3 py-1.5 text-xs font-medium transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-indigo-500 focus-visible:ring-offset-2"
          :class="secondaryButtonClass"
          @click="loadStats(true)"
        >
          Retry
        </button>
      </div>

      <!-- Library -->
      <section
        aria-labelledby="stats-library-heading"
        class="mb-6 rounded-2xl border p-5 shadow-lg"
        :class="cardClass"
      >
        <div class="flex items-start gap-3">
          <span
            class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
            :class="toneChipClass('indigo')"
            aria-hidden="true"
          >
            <svg class="h-5 w-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                stroke-width="2"
                d="M4 16l4.586-4.586a2 2 0 012.828 0L16 16m-2-2l1.586-1.586a2 2 0 012.828 0L20 14m-6-6h.01M6 20h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v12a2 2 0 002 2z"
              />
            </svg>
          </span>
          <div class="min-w-0">
            <h2 id="stats-library-heading" class="text-lg font-semibold" :class="titleClass">
              Library
            </h2>
            <p class="mt-0.5 text-xs leading-relaxed" :class="mutedTextClass">
              All photos and videos in your Immich library, and how many you've reviewed in Swipe.
            </p>
          </div>
        </div>

        <div class="mt-5">
          <div class="mb-2 flex items-center justify-between gap-2">
            <p id="stats-library-progress-label" class="text-xs font-medium" :class="bodyTextClass">
              Review progress
            </p>
            <p class="text-sm font-semibold tabular-nums" :class="titleClass">
              {{ libraryPercent }}%
            </p>
          </div>
          <div
            class="h-2 w-full overflow-hidden rounded-full"
            :class="uiStore.isDarkMode ? 'bg-gray-800' : 'bg-gray-200'"
            role="progressbar"
            aria-labelledby="stats-library-progress-label"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-valuenow="libraryPercent"
          >
            <div
              class="h-full rounded-full transition-all duration-500"
              :class="libraryPercent >= 100 ? 'bg-green-500' : 'bg-blue-500'"
              :style="{ width: libraryPercent + '%' }"
            ></div>
          </div>
        </div>

        <div class="mt-5 grid grid-cols-2 gap-3 sm:grid-cols-3">
          <div
            v-for="tile in libraryTiles"
            :key="tile.testid"
            class="rounded-xl border p-3.5"
            :class="tileClass"
          >
            <div class="flex items-center justify-between gap-2">
              <p class="text-2xl font-semibold leading-none tabular-nums" :class="toneValueClass(tile.tone)">
                <span :data-testid="tile.testid">{{ formatCount(tile.value) }}</span>
              </p>
              <span
                class="flex h-6 w-6 shrink-0 items-center justify-center rounded-md"
                :class="toneChipClass(tile.tone)"
                aria-hidden="true"
              >
                <svg class="h-3.5 w-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path
                    v-for="(d, i) in tile.icon"
                    :key="i"
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    stroke-width="2"
                    :d="d"
                  />
                </svg>
              </span>
            </div>
            <p
              class="mt-2 text-[11px] font-medium uppercase tracking-wider leading-tight"
              :class="mutedTextClass"
            >
              {{ tile.label }}
            </p>
          </div>
        </div>

        <p class="mt-4 text-xs leading-relaxed" :class="mutedTextClass">
          Kept, deleted, skipped and reviewed count this account's review history in Swipe.
          Remaining is the part of the library you haven't reviewed yet.
        </p>
      </section>

      <!-- Cleanup -->
      <section
        aria-labelledby="stats-cleanup-heading"
        class="rounded-2xl border p-5 shadow-lg"
        :class="cardClass"
      >
        <div class="flex items-start gap-3">
          <span
            class="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
            :class="toneChipClass('purple')"
            aria-hidden="true"
          >
            <svg class="h-5 w-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                stroke-width="2"
                d="M8 16H6a2 2 0 01-2-2V6a2 2 0 012-2h8a2 2 0 012 2v2m-6 12h8a2 2 0 002-2v-8a2 2 0 00-2-2h-8a2 2 0 00-2 2v8a2 2 0 002 2z"
              />
            </svg>
          </span>
          <div class="min-w-0">
            <h2 id="stats-cleanup-heading" class="text-lg font-semibold" :class="titleClass">
              Cleanup
            </h2>
            <p class="mt-0.5 text-xs leading-relaxed" :class="mutedTextClass">
              Covers the Cleanup → Duplicates review scope: duplicate groups Immich found, and how
              many of those assets you've reviewed in Swipe.
            </p>
          </div>
        </div>

        <div class="mt-5">
          <div class="mb-2 flex items-center justify-between gap-2">
            <p id="stats-cleanup-progress-label" class="text-xs font-medium" :class="bodyTextClass">
              Duplicate review progress
            </p>
            <p class="text-sm font-semibold tabular-nums" :class="titleClass">
              {{ cleanupPercent }}%
            </p>
          </div>
          <div
            class="h-2 w-full overflow-hidden rounded-full"
            :class="uiStore.isDarkMode ? 'bg-gray-800' : 'bg-gray-200'"
            role="progressbar"
            aria-labelledby="stats-cleanup-progress-label"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-valuenow="cleanupPercent"
          >
            <div
              class="h-full rounded-full transition-all duration-500"
              :class="cleanupPercent >= 100 ? 'bg-green-500' : 'bg-blue-500'"
              :style="{ width: cleanupPercent + '%' }"
            ></div>
          </div>
        </div>

        <div class="mt-5 grid grid-cols-2 gap-3 md:grid-cols-4">
          <div
            v-for="tile in cleanupTiles"
            :key="tile.testid"
            class="rounded-xl border p-3.5"
            :class="tileClass"
          >
            <div class="flex items-center justify-between gap-2">
              <p class="text-2xl font-semibold leading-none tabular-nums" :class="toneValueClass(tile.tone)">
                <span :data-testid="tile.testid">{{ formatCount(tile.value) }}</span>
              </p>
              <span
                class="flex h-6 w-6 shrink-0 items-center justify-center rounded-md"
                :class="toneChipClass(tile.tone)"
                aria-hidden="true"
              >
                <svg class="h-3.5 w-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path
                    v-for="(d, i) in tile.icon"
                    :key="i"
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    stroke-width="2"
                    :d="d"
                  />
                </svg>
              </span>
            </div>
            <p
              class="mt-2 text-[11px] font-medium uppercase tracking-wider leading-tight"
              :class="mutedTextClass"
            >
              {{ tile.label }}
            </p>
          </div>
        </div>

        <p class="mt-4 text-xs leading-relaxed" :class="mutedTextClass">
          Duplicate groups and assets come from Immich's duplicate detection. Reviewed and
          remaining are tracked per account in Swipe.
        </p>
      </section>
    </template>
  </main>
</template>
