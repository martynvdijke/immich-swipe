import { defineStore } from 'pinia'
import { ref } from 'vue'
import { useAuthStore } from './auth'

/** Admin-side FCM configuration for the Android app. */
export const usePushSettingsStore = defineStore('pushSettings', () => {
  const enabled = ref(false)
  const projectId = ref('')
  const firebaseApiKey = ref('')
  const firebaseAppId = ref('')
  const firebaseSenderId = ref('')
  const hasServiceAccount = ref(false)
  const configured = ref(false)
  const databaseConfigured = ref(false)
  const loading = ref(false)
  const error = ref('')

  async function fetch() {
    loading.value = true
    error.value = ''
    try {
      const auth = useAuthStore()
      const res = await window.fetch('/api/admin/push', { headers: auth.authHeader as Record<string, string> })
      if (!res.ok) throw new Error('failed')
      const data = await res.json()
      enabled.value = !!data.enabled
      projectId.value = data.project_id || ''
      firebaseApiKey.value = data.firebase_api_key || ''
      firebaseAppId.value = data.firebase_app_id || ''
      firebaseSenderId.value = data.firebase_sender_id || ''
      hasServiceAccount.value = !!data.has_service_account
      configured.value = !!data.configured
      databaseConfigured.value = !!data.database_configured
    } catch (e: unknown) {
      error.value = e instanceof Error ? e.message : 'failed'
    } finally { loading.value = false }
  }

  async function save(payload: {
    enabled: boolean
    projectId: string
    firebaseApiKey: string
    firebaseAppId: string
    firebaseSenderId: string
    serviceAccountJson: string
    clearServiceAccount: boolean
  }) {
    const auth = useAuthStore()
    const res = await window.fetch('/api/admin/push', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', ...(auth.authHeader as Record<string, string>) },
      body: JSON.stringify({
        enabled: payload.enabled,
        project_id: payload.projectId,
        firebase_api_key: payload.firebaseApiKey,
        firebase_app_id: payload.firebaseAppId,
        firebase_sender_id: payload.firebaseSenderId,
        service_account_json: payload.serviceAccountJson,
        clear_service_account: payload.clearServiceAccount,
      }),
    })
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error || 'save failed')
    }
    await fetch()
  }

  async function sendTest(): Promise<{ sent: number; failed: number }> {
    const auth = useAuthStore()
    const res = await window.fetch('/api/admin/push/test', {
      method: 'POST',
      headers: { ...(auth.authHeader as Record<string, string>) },
    })
    if (!res.ok) {
      const data = await res.json().catch(() => ({}))
      throw new Error(data.error || 'send failed')
    }
    return res.json()
  }

  return {
    enabled, projectId, firebaseApiKey, firebaseAppId, firebaseSenderId,
    hasServiceAccount, configured, databaseConfigured, loading, error,
    fetch, save, sendTest,
  }
})
