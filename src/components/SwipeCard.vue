<script setup lang="ts">
import { ref, computed, watch, onBeforeUnmount, nextTick } from 'vue'
import { useSwipe } from '@/composables/useSwipe'
import { useUiStore } from '@/stores/ui'
import { useAuthStore } from '@/stores/auth'
import type { ImmichAsset } from '@/types/immich'

const props = defineProps<{
  asset: ImmichAsset
  /** Name of the selected review person; shown as a badge on the card. */
  personName?: string
}>()

const emit = defineEmits<{
  keep: []
  delete: []
  /** Tap/click (not a swipe) on the media: open the full-resolution detail view. */
  inspect: []
  /** Whether the current asset's media has loaded and review actions are allowed. */
  mediaStatus: [ready: boolean]
}>()

const uiStore = useUiStore()
const authStore = useAuthStore()

const cardRef = ref<HTMLElement | null>(null)
const imageLoaded = ref(false)
const imageError = ref(false)
const imageBlobUrl = ref<string | null>(null)
const videoBlobUrl = ref<string | null>(null)
const videoError = ref(false)
const videoLoading = ref(false)
const videoRef = ref<HTMLVideoElement | null>(null)
const videoAbortController = ref<AbortController | null>(null)
let autoplayCleanup: (() => void) | null = null
const assetPageUrl = computed(() => {
  if (!authStore.immichServerUrl) return ''
  try {
    const base = authStore.immichServerUrl.endsWith('/')
      ? authStore.immichServerUrl
      : `${authStore.immichServerUrl}/`
    return new URL(`photos/${encodeURIComponent(props.asset.id)}`, base).toString()
  } catch {
    return ''
  }
})
const canOpenInImmich = computed(() => assetPageUrl.value.length > 0)

const isVideo = computed(() => props.asset.type === 'VIDEO')
const isMediaLoaded = computed(() =>
  isVideo.value
    ? !!videoBlobUrl.value && !videoError.value && !videoLoading.value
    : imageLoaded.value && !imageError.value && !!imageBlobUrl.value,
)

watch(isMediaLoaded, (ready) => emit('mediaStatus', ready), { immediate: true })

// composable
const { isSwiping, swipeOffset, swipeDirection } = useSwipe(cardRef, {
  threshold: 100,
  onSwipeRight: () => {
    if (isMediaLoaded.value) emit('keep')
  },
  onSwipeLeft: () => {
    if (isMediaLoaded.value) emit('delete')
  },
})

// transform based on swipe
const cardStyle = computed(() => {
  if (!isSwiping.value) {
    return {
      transform: 'translateX(0) rotate(0deg)',
      transition: 'transform 0.3s ease-out',
    }
  }

  const rotation = swipeOffset.value * 0.05
  return {
    transform: `translateX(${swipeOffset.value}px) rotate(${rotation}deg)`,
    transition: 'none',
  }
})

// Overlay indicator opacity
const keepIndicatorOpacity = computed(() => {
  if (swipeDirection.value === 'right') {
    return Math.min(Math.abs(swipeOffset.value) / 100, 1)
  }
  return 0
})

const deleteIndicatorOpacity = computed(() => {
  if (swipeDirection.value === 'left') {
    return Math.min(Math.abs(swipeOffset.value) / 100, 1)
  }
  return 0
})

function cleanupAutoplay() {
  if (autoplayCleanup) {
    autoplayCleanup()
    autoplayCleanup = null
  }
}

function configureInlinePlayback(video: HTMLVideoElement) {
  video.playsInline = true
  video.setAttribute('playsinline', '')
  video.setAttribute('webkit-playsinline', '')
}

function buildAssetApiUrl(path: string): string {
  const normalizedPath = path.startsWith('/') ? path.slice(1) : path
  return `/api/assets/${props.asset.id}/${normalizedPath}`
}

function getAuthHeaders(): Record<string, string> {
  return authStore.authHeader
}

function openInImmich() {
  const url = assetPageUrl.value
  if (!url) return
  const isMobile = /Android|iPhone|iPad|iPod/i.test(navigator.userAgent)
  if (isMobile) {
    window.location.assign(url)
    return
  }
  const opened = window.open(url, '_blank', 'noopener')
  if (!opened) {
    window.location.assign(url)
  }
}

// Tap/click detection that excludes drags: only a short press with minimal
// movement opens the detail overlay. Videos are excluded — their surface is
// owned by the native player controls.
let pressStart: { x: number; y: number; t: number } | null = null

function onMediaPointerDown(e: PointerEvent) {
  if (isVideo.value || !e.isPrimary) return
  pressStart = { x: e.clientX, y: e.clientY, t: Date.now() }
}

function onMediaPointerUp(e: PointerEvent) {
  if (!pressStart || !e.isPrimary) return
  const dx = e.clientX - pressStart.x
  const dy = e.clientY - pressStart.y
  const dt = Date.now() - pressStart.t
  pressStart = null
  if (Math.hypot(dx, dy) < 10 && dt < 300) {
    emit('inspect')
  }
}

// Fetch image with auth headers
async function fetchImage() {
  imageLoaded.value = false
  imageError.value = false

  // Revoke old blob URL
  if (imageBlobUrl.value) {
    URL.revokeObjectURL(imageBlobUrl.value)
    imageBlobUrl.value = null
  }

  try {
    const url = buildAssetApiUrl('thumbnail?size=preview')
    const response = await fetch(url, {
      headers: getAuthHeaders(),
    })

    if (!response.ok) {
      throw new Error(`HTTP ${response.status}`)
    }

    const blob = await response.blob()
    imageBlobUrl.value = URL.createObjectURL(blob)
    imageLoaded.value = true
  } catch (e) {
    console.error('Failed to load image:', e)
    imageError.value = true
  }
}

function cleanupVideo() {
  cleanupAutoplay()
  if (videoAbortController.value) {
    videoAbortController.value.abort()
    videoAbortController.value = null
  }
  if (videoRef.value) {
    videoRef.value.pause()
    videoRef.value.currentTime = 0
  }
  if (videoBlobUrl.value) {
    URL.revokeObjectURL(videoBlobUrl.value)
    videoBlobUrl.value = null
  }
  videoError.value = false
  videoLoading.value = false
}

async function fetchVideo() {
  // Revoke old blob URL and cancel previous request
  cleanupVideo()

  videoLoading.value = true
  videoError.value = false

  const controller = new AbortController()
  videoAbortController.value = controller

  try {
    const url = buildAssetApiUrl('original')
    const response = await fetch(url, {
      headers: getAuthHeaders(),
      signal: controller.signal,
    })

    if (!response.ok) {
      throw new Error(`HTTP ${response.status}`)
    }

    const blob = await response.blob()
    videoBlobUrl.value = URL.createObjectURL(blob)
  } catch (e) {
    if (controller.signal.aborted) {
      return
    }
    console.error('Failed to load video:', e)
    videoError.value = true
  } finally {
    videoLoading.value = false
    videoAbortController.value = null
  }
}

function cleanupAllMedia() {
  if (imageBlobUrl.value) {
    URL.revokeObjectURL(imageBlobUrl.value)
    imageBlobUrl.value = null
  }
  imageLoaded.value = false
  imageError.value = false
  cleanupVideo()
}

function retryMedia() {
  if (isVideo.value) {
    void fetchVideo()
  } else {
    void fetchImage()
  }
}

// Watch asset changes
watch(() => props.asset.id, () => {
  cleanupAllMedia()
  if (isVideo.value) {
    fetchVideo()
  } else {
    fetchImage()
  }
}, { immediate: true })

watch([videoBlobUrl, () => videoRef.value], async ([newUrl, video]) => {
  cleanupAutoplay()
  if (!newUrl || !isVideo.value || !video) return
  await nextTick()
  if (videoRef.value !== video || videoBlobUrl.value !== newUrl) return
  configureInlinePlayback(video)
  video.muted = true
  video.defaultMuted = true

  const unmuteVideo = () => {
    if (videoRef.value !== video || videoBlobUrl.value !== newUrl) return
    video.muted = false
    video.defaultMuted = false
  }

  const attemptAutoplay = () => {
    if (videoRef.value !== video || videoBlobUrl.value !== newUrl) return
    video.play()
      .then(() => {
        unmuteVideo()
      })
      .catch(() => {
        // Autoplay can be blocked; keep unmuted for manual play.
        // unmuteVideo()
      })
  }

  const onReady = () => attemptAutoplay()
  video.addEventListener('loadeddata', onReady, { once: true })
  video.addEventListener('canplay', onReady, { once: true })
  autoplayCleanup = () => {
    video.removeEventListener('loadeddata', onReady)
    video.removeEventListener('canplay', onReady)
  }

  attemptAutoplay()
})

onBeforeUnmount(() => {
  cleanupAllMedia()
})

// Let the parent reuse the already-downloaded video stream (detail overlay).
defineExpose({
  videoBlobUrl,
})

// obvious things are obvious
const formattedDate = computed(() => {
  const date = new Date(props.asset.localDateTime || props.asset.fileCreatedAt)
  return date.toLocaleDateString(undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
  })
})

// Person badge: prefer the known selected person name; otherwise use the
// asset's own people array as best-effort enrichment (shape varies by Immich
// version, so only objects with a string `name` field are considered).
const personBadgeLabel = computed(() => {
  if (props.personName) return props.personName
  const names: string[] = []
  for (const person of props.asset.people ?? []) {
    if (
      person &&
      typeof person === 'object' &&
      'name' in person &&
      typeof (person as { name: unknown }).name === 'string'
    ) {
      const name = (person as { name: string }).name
      if (name && !names.includes(name)) names.push(name)
    }
  }
  return names.join(', ')
})
</script>

<template>
  <div
    ref="cardRef"
    class="relative w-full h-full flex items-center justify-center select-none cursor-grab active:cursor-grabbing"
    :style="cardStyle"
  >
    <!-- Image container -->
    <div class="relative w-full h-full flex items-center justify-center overflow-hidden rounded-2xl">
      <!-- Loading placeholder -->
      <div
        v-if="(isVideo && (videoLoading || (!videoBlobUrl && !videoError))) || (!isVideo && !imageLoaded && !imageError)"
        class="absolute inset-0 flex items-center justify-center"
        :class="uiStore.isDarkMode ? 'bg-gray-800' : 'bg-gray-200'"
      >
        <div class="w-8 h-8 border-4 border-t-transparent rounded-full animate-spin"
          :class="uiStore.isDarkMode ? 'border-white/50' : 'border-gray-500'"
        ></div>
      </div>

      <!-- Error state -->
      <div
        v-if="(isVideo && videoError) || (!isVideo && imageError)"
        class="absolute inset-0 flex flex-col items-center justify-center gap-3 p-4 text-center"
        :class="uiStore.isDarkMode ? 'bg-gray-800 text-gray-400' : 'bg-gray-200 text-gray-600'"
        role="alert"
      >
        <svg class="w-16 h-16" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M4 16l4.586-4.586a2 2 0 012.828 0L16 16m-2-2l1.586-1.586a2 2 0 012.828 0L20 14m-6-6h.01M6 20h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v12a2 2 0 002 2z" />
        </svg>
        <p>Failed to load media</p>
        <div class="flex flex-wrap items-center justify-center gap-2">
          <button
            type="button"
            class="px-4 py-2 rounded-full text-sm font-medium bg-blue-600 text-white hover:bg-blue-700 active:scale-95 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/80 transition"
            @click.stop="retryMedia"
            @pointerdown.stop
            @touchstart.stop
            @mousedown.stop
          >
            Retry
          </button>
          <button
            v-if="canOpenInImmich"
            type="button"
            class="px-4 py-2 rounded-full text-sm font-medium border border-current/40 hover:bg-black/10 active:scale-95 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-current transition"
            @click.stop="openInImmich"
            @pointerdown.stop
            @touchstart.stop
            @mousedown.stop
          >
            Open in Immich
          </button>
        </div>
      </div>

      <!-- Actual image -->
      <img
        v-if="!isVideo && imageBlobUrl"
        :src="imageBlobUrl"
        :alt="asset.originalFileName"
        class="w-full h-full object-contain cursor-zoom-in"
        draggable="false"
        @pointerdown="onMediaPointerDown"
        @pointerup="onMediaPointerUp"
        @pointercancel="onMediaPointerUp"
      />

      <!-- Actual video -->
      <video
        v-else-if="isVideo && videoBlobUrl && !videoError"
        ref="videoRef"
        :src="videoBlobUrl"
        class="w-full h-full object-contain"
        playsinline
        webkit-playsinline
        loop
        controls
      />

      <!-- KEEP (right swipe) -->
      <div
        class="absolute inset-0 bg-green-500/30 flex items-center justify-center pointer-events-none transition-opacity"
        :style="{ opacity: keepIndicatorOpacity }"
      >
        <div class="bg-green-500 text-white px-8 py-4 rounded-xl text-2xl font-bold transform -rotate-12 border-4 border-white">
          KEEP
        </div>
      </div>

      <!-- DELETE (left swipe) -->
      <div
        class="absolute inset-0 bg-red-500/30 flex items-center justify-center pointer-events-none transition-opacity"
        :style="{ opacity: deleteIndicatorOpacity }"
      >
        <div class="bg-red-500 text-white px-8 py-4 rounded-xl text-2xl font-bold transform rotate-12 border-4 border-white">
          DELETE
        </div>
      </div>
    </div>

    <!-- Person badge -->
    <span
      v-if="personBadgeLabel"
      class="absolute top-3 left-3 z-10 max-w-[70%] px-3 py-1 rounded-full text-xs font-medium bg-black/50 text-white backdrop-blur-sm truncate pointer-events-none"
    >
      {{ personBadgeLabel }}
    </span>

    <!-- media info -->
    <div
      class="absolute bottom-0 left-0 right-0 p-4 bg-gradient-to-t from-black/70 to-transparent rounded-b-2xl"
    >
      <div class="flex items-start gap-3">
        <button
          type="button"
          class="inline-flex items-center justify-center w-8 h-8 rounded-full bg-black/40 text-white shadow-lg backdrop-blur-sm transition hover:bg-black/60 active:scale-95 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-white/80 cursor-pointer disabled:cursor-not-allowed disabled:opacity-40 shrink-0"
          :disabled="!canOpenInImmich"
          aria-label="Open in Immich"
          title="Open in Immich"
          @click.stop="openInImmich"
          @pointerdown.stop
          @touchstart.stop
          @mousedown.stop
        >
          <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M7 17L17 7M10 7h7v7" />
          </svg>
        </button>
        <div class="min-w-0">
          <p class="text-white text-sm truncate">{{ asset.originalFileName }}</p>
          <p class="text-white/70 text-xs">{{ formattedDate }}</p>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
img {
  -webkit-user-drag: none;
  user-select: none;
}
</style>
