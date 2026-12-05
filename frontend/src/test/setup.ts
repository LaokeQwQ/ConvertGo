import { afterEach, vi } from 'vitest'
import { cleanup } from '@testing-library/svelte'

Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: (query: string) => ({
    matches: false, media: query, onchange: null,
    addListener() {}, removeListener() {},
    addEventListener() {}, removeEventListener() {}, dispatchEvent() { return true },
  }),
})

Object.defineProperty(window, 'runtime', {
  configurable: true,
  value: {
    EventsOnMultiple: () => () => {},
    EventsOff() {},
    EventsOffAll() {},
    OnFileDrop() {},
    OnFileDropOff() {},
    WindowSetBackgroundColour() {},
    WindowSetDarkTheme() {},
    WindowSetLightTheme() {},
    WindowSetSystemDefaultTheme() {},
    WindowSetTitle() {},
  },
})

if (typeof window !== 'undefined') {
  Object.defineProperty(window, 'scrollTo', {
    writable: true,
    value: () => {},
  })
}

if (typeof Element !== 'undefined' && typeof Element.prototype.getAnimations !== 'function') {
  Element.prototype.getAnimations = () => []
}

if (typeof Element !== 'undefined' && typeof Element.prototype.animate !== 'function') {
  Element.prototype.animate = function animate() {
    const animation: {
      onfinish: (() => void) | null
      oncancel: (() => void) | null
      finished: Promise<void>
      cancel: () => void
      finish: () => void
      play: () => void
      pause: () => void
      currentTime: number
      playbackRate: number
    } = {
      onfinish: null,
      oncancel: null,
      finished: Promise.resolve(),
      cancel() { this.oncancel?.() },
      finish() { this.onfinish?.() },
      play() {},
      pause() {},
      currentTime: 0,
      playbackRate: 1,
    }
    queueMicrotask(() => { animation.onfinish?.() })
    return animation as unknown as Animation
  }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  document.documentElement.removeAttribute('style')
  delete document.documentElement.dataset.theme
  document.title = ''
})
