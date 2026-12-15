import { nextTick, onBeforeUnmount, watch, type Ref } from 'vue'

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'textarea:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(',')

interface FocusTrapOptions {
  /** Optional custom initial focus target; defaults to the first focusable element. */
  initialFocus?: () => HTMLElement | null
}

/**
 * Traps Tab focus inside `containerRef` while `isOpen()` is true and restores
 * focus to the previously active element once it closes.
 */
export function useFocusTrap(
  containerRef: Ref<HTMLElement | null>,
  isOpen: () => boolean,
  options: FocusTrapOptions = {},
) {
  let previouslyFocused: HTMLElement | null = null

  function focusableElements(): HTMLElement[] {
    const container = containerRef.value
    if (!container) return []
    return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR))
  }

  function handleKeydown(event: KeyboardEvent) {
    if (event.key !== 'Tab' || !isOpen()) return
    const container = containerRef.value
    if (!container) return

    const items = focusableElements()
    if (items.length === 0) {
      event.preventDefault()
      container.focus()
      return
    }

    const first = items[0]
    const last = items[items.length - 1]
    const active = document.activeElement as HTMLElement | null

    if (event.shiftKey) {
      if (!active || active === first || !container.contains(active)) {
        event.preventDefault()
        last.focus()
      }
    } else if (!active || active === last || !container.contains(active)) {
      event.preventDefault()
      first.focus()
    }
  }

  function activate() {
    if (typeof document === 'undefined') return
    previouslyFocused = document.activeElement as HTMLElement | null
    document.addEventListener('keydown', handleKeydown)
    void nextTick(() => {
      if (!isOpen()) return
      const container = containerRef.value
      if (!container) return
      const target = options.initialFocus?.() ?? focusableElements()[0] ?? container
      if (target === container && !container.hasAttribute('tabindex')) {
        container.setAttribute('tabindex', '-1')
      }
      target.focus()
    })
  }

  function deactivate() {
    if (typeof document === 'undefined') return
    document.removeEventListener('keydown', handleKeydown)
    const restoreTarget = previouslyFocused
    previouslyFocused = null
    if (restoreTarget && typeof restoreTarget.focus === 'function' && restoreTarget.isConnected) {
      restoreTarget.focus()
    }
  }

  watch(
    isOpen,
    (open) => {
      if (open) activate()
      else deactivate()
    },
    { immediate: true },
  )

  onBeforeUnmount(() => {
    if (typeof document === 'undefined') return
    document.removeEventListener('keydown', handleKeydown)
  })
}
