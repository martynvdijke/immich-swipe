<script setup lang="ts">
import { ref } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { useUiStore } from '@/stores/ui'

interface AuditEntry {
  id: number
  created_at: string
  actor_type: string
  actor_username: string
  actor_name: string
  actor_role: string
  auth_method: string
  ip: string
  user_agent: string
  action: string
  entity_type: string
  entity_id: string
  summary: string
  metadata: Record<string, unknown> | string
  outcome: string
  http_status: number
  method: string
  path: string
}

const uiStore = useUiStore()
const actor = ref('')
const action = ref('')
const entityType = ref('')
const ip = ref('')
const status = ref('')
const loading = ref(false)
const error = ref('')
const entries = ref<AuditEntry[]>([])
const total = ref(0)
const limit = ref(50)
const offset = ref(0)
const loaded = ref(false)
const expanded = ref<number | null>(null)

function metadataText(entry: AuditEntry): string {
  if (typeof entry.metadata === 'string') return entry.metadata
  try {
    return JSON.stringify(entry.metadata)
  } catch {
    return '{}'
  }
}

async function load(resetOffset = false) {
  if (resetOffset) offset.value = 0
  loading.value = true
  error.value = ''
  try {
    const auth = useAuthStore()
    const params = new URLSearchParams()
    if (actor.value.trim()) params.set('actor', actor.value.trim())
    if (action.value.trim()) params.set('action', action.value.trim())
    if (entityType.value.trim()) params.set('entity_type', entityType.value.trim())
    if (ip.value.trim()) params.set('ip', ip.value.trim())
    if (status.value) params.set('status', status.value)
    params.set('limit', String(limit.value))
    params.set('offset', String(offset.value))
    const res = await window.fetch(`/api/admin/audit?${params.toString()}`, {
      headers: auth.authHeader as Record<string, string>,
    })
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error || 'failed to load audit log')
    }
    const data = await res.json()
    entries.value = Array.isArray(data.entries) ? data.entries : []
    total.value = typeof data.total === 'number' ? data.total : entries.value.length
    loaded.value = true
    expanded.value = null
  } catch (e: unknown) {
    error.value = e instanceof Error ? e.message : 'failed to load audit log'
  } finally {
    loading.value = false
  }
}

function nextPage() {
  if (offset.value + limit.value >= total.value) return
  offset.value += limit.value
  void load()
}

function prevPage() {
  offset.value = Math.max(0, offset.value - limit.value)
  void load()
}

function outcomeClass(outcome: string) {
  if (outcome === 'success') return 'text-green-600'
  if (outcome === 'denied') return 'text-amber-600'
  return 'text-red-500'
}
</script>

<template>
  <section
    class="rounded-2xl shadow-lg border p-5 mb-6"
    :class="uiStore.isDarkMode ? 'bg-gray-900 border-gray-800' : 'bg-white border-gray-200'"
    data-testid="audit-log-section"
  >
    <h2 class="font-semibold" :class="uiStore.isDarkMode ? 'text-white' : 'text-gray-900'">Audit log</h2>
    <p class="text-xs mt-0.5 mb-4" :class="uiStore.isDarkMode ? 'text-gray-400' : 'text-gray-500'">
      Account and operation history: who did what, to which record, from which IP and with what outcome.
    </p>

    <div class="grid grid-cols-2 gap-2 mb-3">
      <input v-model="actor" placeholder="Actor" aria-label="Filter by actor" data-testid="audit-filter-actor" class="px-3 py-2 rounded-lg border text-sm" :class="uiStore.isDarkMode ? 'bg-gray-800 border-gray-700 text-white' : 'bg-gray-50 border-gray-300 text-gray-900'" />
      <input v-model="action" placeholder="Action (e.g. auth.login.success)" aria-label="Filter by action" data-testid="audit-filter-action" class="px-3 py-2 rounded-lg border text-sm" :class="uiStore.isDarkMode ? 'bg-gray-800 border-gray-700 text-white' : 'bg-gray-50 border-gray-300 text-gray-900'" />
      <input v-model="entityType" placeholder="Entity type" aria-label="Filter by entity type" data-testid="audit-filter-entity-type" class="px-3 py-2 rounded-lg border text-sm" :class="uiStore.isDarkMode ? 'bg-gray-800 border-gray-700 text-white' : 'bg-gray-50 border-gray-300 text-gray-900'" />
      <input v-model="ip" placeholder="IP address" aria-label="Filter by IP" data-testid="audit-filter-ip" class="px-3 py-2 rounded-lg border text-sm" :class="uiStore.isDarkMode ? 'bg-gray-800 border-gray-700 text-white' : 'bg-gray-50 border-gray-300 text-gray-900'" />
      <select v-model="status" aria-label="Filter by status" data-testid="audit-filter-status" class="px-3 py-2 rounded-lg border text-sm" :class="uiStore.isDarkMode ? 'bg-gray-800 border-gray-700 text-white' : 'bg-gray-50 border-gray-300 text-gray-900'">
        <option value="">Any outcome</option>
        <option value="success">success</option>
        <option value="failure">failure</option>
        <option value="denied">denied</option>
      </select>
      <button type="button" data-testid="audit-load-btn" @click="load(true)" :disabled="loading" class="px-4 py-2 rounded-full text-sm font-medium border bg-indigo-600 text-white disabled:opacity-40">
        {{ loading ? 'Loading…' : 'Load audit log' }}
      </button>
    </div>

    <p v-if="error" class="text-xs text-red-500 mb-2" data-testid="audit-error">{{ error }}</p>

    <div v-if="loaded && entries.length === 0" class="text-xs opacity-70">No audit entries match these filters.</div>

    <div v-if="entries.length > 0" class="overflow-x-auto">
      <table class="w-full text-xs text-left" data-testid="audit-table">
        <thead>
          <tr :class="uiStore.isDarkMode ? 'text-gray-400' : 'text-gray-500'">
            <th class="py-1 pr-2 font-medium">Time (UTC)</th>
            <th class="py-1 pr-2 font-medium">Actor</th>
            <th class="py-1 pr-2 font-medium">IP</th>
            <th class="py-1 pr-2 font-medium">Action</th>
            <th class="py-1 pr-2 font-medium">Entity</th>
            <th class="py-1 pr-2 font-medium">Summary</th>
            <th class="py-1 font-medium">Status</th>
          </tr>
        </thead>
        <tbody>
          <template v-for="entry in entries" :key="entry.id">
            <tr class="border-t cursor-pointer" :class="uiStore.isDarkMode ? 'border-gray-800' : 'border-gray-100'" @click="expanded = expanded === entry.id ? null : entry.id">
              <td class="py-1 pr-2 whitespace-nowrap">{{ entry.created_at.slice(0, 19).replace('T', ' ') }}</td>
              <td class="py-1 pr-2">{{ entry.actor_username || entry.actor_name || entry.actor_type || 'anonymous' }}</td>
              <td class="py-1 pr-2 whitespace-nowrap">{{ entry.ip }}</td>
              <td class="py-1 pr-2 font-mono">{{ entry.action }}</td>
              <td class="py-1 pr-2">{{ entry.entity_type }}<span v-if="entry.entity_id"> #{{ entry.entity_id }}</span></td>
              <td class="py-1 pr-2">{{ entry.summary }}</td>
              <td class="py-1"><span :class="outcomeClass(entry.outcome)">{{ entry.outcome || entry.http_status }}</span></td>
            </tr>
            <tr v-if="expanded === entry.id">
              <td colspan="7" class="pb-2">
                <div class="rounded-lg p-2 font-mono break-all" :class="uiStore.isDarkMode ? 'bg-gray-800 text-gray-200' : 'bg-gray-50 text-gray-700'">
                  <div>{{ entry.method }} {{ entry.path }} · HTTP {{ entry.http_status }} · auth: {{ entry.auth_method }} · role: {{ entry.actor_role || '—' }}</div>
                  <div v-if="entry.user_agent">UA: {{ entry.user_agent }}</div>
                  <div>Metadata: {{ metadataText(entry) }}</div>
                </div>
              </td>
            </tr>
          </template>
        </tbody>
      </table>
    </div>

    <div v-if="loaded && total > limit" class="flex items-center gap-3 mt-3 text-xs">
      <button type="button" @click="prevPage" :disabled="offset === 0 || loading" class="px-3 py-1 rounded-full border disabled:opacity-40">Previous</button>
      <span>{{ offset + 1 }}–{{ Math.min(offset + limit, total) }} of {{ total }}</span>
      <button type="button" @click="nextPage" :disabled="offset + limit >= total || loading" class="px-3 py-1 rounded-full border disabled:opacity-40">Next</button>
    </div>
  </section>
</template>
