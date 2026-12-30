import type { Berth, BerthClient } from './berth.js'

type Handler = (params: unknown, signal: AbortSignal) => unknown | Promise<unknown>
export type BerthTheme = { dark: boolean; lang: string; tokens: Record<string, string> }
export interface BerthHostOptions extends Berth.OpenPageRequest {
  pageOrigin: string
  bridgeOrigin: string
  reads?: Record<string, Handler>
  actions?: Record<string, Handler>
  context?: Record<string, unknown>
  theme?: BerthTheme
  visible?: boolean
  onSize?(height: number): void
  onError?(error: unknown): void
  signal?: AbortSignal
}

function endpoint(raw: string | undefined, origin: string) {
  const url = new URL(raw ?? '')
  if (url.origin !== origin || url.protocol !== 'https:' || url.username || url.password || url.search || url.hash) {
    throw new TypeError('Untrusted Berth endpoint')
  }
  return url
}

function validate(page: Berth.OpenPageResponse, options: BerthHostOptions) {
  const url = endpoint(page.url, options.pageOrigin)
  const bridge = endpoint(page.bridgeUrl, options.bridgeOrigin)
  const expires = Date.parse(page.expireTime ?? '')
  if (!/^\/v\/[^/]+\/[^/]+\/.+/.test(url.pathname) || !bridge.pathname.endsWith('/v1/bridge') ||
      !page.token || /\s|^(?:[a-z][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_/i.test(page.token) ||
      !(expires > Date.now() + 1000)) throw new Error('Invalid hosted page grant')
  return { url: url.href, bridge_url: bridge.href, token: page.token, permissions: [...new Set(page.permissions)].sort(), expires }
}

type PageClient = Pick<BerthClient, 'openPage'>
type Grant = ReturnType<typeof validate>

/** One trusted, versioned Berth page in a dedicated sandboxed iframe. */
export class BerthHost {
  readonly #stop = new AbortController()
  readonly #options: BerthHostOptions
  readonly #frame: HTMLIFrameElement
  readonly #client: PageClient
  #grant: Grant
  #loaded = false
  #hello?: number
  #ready = false
  #timer?: ReturnType<typeof setTimeout>
  #pending?: Promise<void>

  static async open(client: PageClient, frame: HTMLIFrameElement, settings: BerthHostOptions): Promise<BerthHost> {
    const options = { ...settings, reads: { ...settings.reads }, actions: { ...settings.actions } }
    const { installId, pageId, signal } = options
    signal?.throwIfAborted()
    const result = await client.openPage({ installId, pageId }, signal)
    signal?.throwIfAborted()
    if (!frame.contentWindow || frame.hasAttribute('srcdoc') || frame.hasAttribute('src')) {
      throw new TypeError('Use a connected, empty iframe')
    }
    return new BerthHost(client, frame, options, validate(result, options))
  }

  private constructor(client: PageClient, frame: HTMLIFrameElement, options: BerthHostOptions, grant: Grant) {
    this.#client = client
    this.#frame = frame
    this.#options = options
    this.#grant = grant
    frame.setAttribute('sandbox', 'allow-scripts allow-forms allow-popups')
    frame.referrerPolicy = 'no-referrer'
    window.addEventListener('message', this.#message)
    frame.addEventListener('load', this.#load)
    options.signal?.addEventListener('abort', this.close, { once: true })
    frame.src = grant.url
    this.#schedule()
  }

  renew(): Promise<void> {
    return this.#pending ??= this.#renew().finally(() => { this.#pending = undefined })
  }

  async #renew() {
    const { installId, pageId } = this.#options
    const { signal } = this.#stop
    signal.throwIfAborted()
    try {
      const result = await this.#client.openPage({ installId, pageId }, signal)
      signal.throwIfAborted()
      const next = validate(result, this.#options)
      if (next.url !== this.#grant.url || next.bridge_url !== this.#grant.bridge_url ||
          JSON.stringify(next.permissions) !== JSON.stringify(this.#grant.permissions)) {
        throw new Error('Page or permissions changed. Reopen the plugin')
      }
      this.#grant = next
      this.#schedule()
      if (this.#ready) this.#send({ event: 'token', data: { token: next.token } })
    } catch (error) {
      this.close()
      throw error
    }
  }

  #schedule() {
    clearTimeout(this.#timer)
    const ttl = this.#grant.expires - Date.now()
    this.#timer = setTimeout(() => {
      void this.renew().catch(error => {
        if (!this.#options.signal?.aborted) this.#options.onError?.(error)
      })
    }, Math.min(2147483647, ttl - Math.min(30_000, ttl / 3)))
  }

  setTheme(theme: BerthTheme) {
    this.#options.theme = theme
    if (this.#ready) this.#send({ event: 'theme', data: theme })
  }

  setVisible(visible: boolean) {
    this.#options.visible = visible
    if (this.#ready) this.#send({ event: 'visibility', data: { visible } })
  }

  sendAction(data: unknown) {
    if (!this.#ready) throw new Error('Page is not ready')
    this.#send({ event: 'action', data })
  }

  readonly close = () => {
    if (this.#stop.signal.aborted) return
    this.#stop.abort()
    clearTimeout(this.#timer)
    this.#ready = false
    this.#grant.token = ''
    this.#options.signal?.removeEventListener('abort', this.close)
    window.removeEventListener('message', this.#message)
    this.#frame.removeEventListener('load', this.#load)
    this.#frame.removeAttribute('src')
  }

  #send(payload: object) {
    if (this.#stop.signal.aborted) return
    if (this.#frame.src !== this.#grant.url || Date.now() >= this.#grant.expires) {
      this.close()
      return
    }
    // Sandboxed frames have an opaque origin. Always address this one window.
    this.#frame.contentWindow?.postMessage({ berth: 1, ...payload }, '*')
  }

  #load = () => {
    if (this.#loaded) return this.close()
    this.#loaded = true
    this.#greet()
  }

  #greet() {
    if (!this.#loaded || !this.#hello || this.#ready) return
    this.#ready = true
    const { token, bridge_url, permissions } = this.#grant
    const { context = {}, theme, visible = true } = this.#options
    this.#send({ id: this.#hello, result: { token, bridge_url, permissions, context, theme, visible } })
  }

  #message = (event: MessageEvent) => {
    const { source, origin, data } = event
    if (!source || source !== this.#frame.contentWindow || origin !== 'null' || data?.berth !== 1) return
    if (this.#frame.src !== this.#grant.url || Date.now() >= this.#grant.expires) return this.close()
    const { id, method, params } = data
    if (id === undefined) {
      if (method === 'size' && Number.isSafeInteger(params?.height) && params.height >= 0) this.#options.onSize?.(params.height)
      if (method === 'error' && typeof params?.message === 'string') this.#options.onError?.(new Error(params.message))
      return
    }
    if (!Number.isSafeInteger(id) || id < 1) return
    if (method === 'hello' && !this.#hello) {
      this.#hello = id
      this.#greet()
      return
    }
    const name = params?.name
    const handlers = method === 'read' ? this.#options.reads : method === 'action' ? this.#options.actions : undefined
    if (!this.#ready || !handlers || typeof name !== 'string' || !Object.hasOwn(handlers, name) ||
        (method === 'read' && !this.#grant.permissions.some(p => p === name || name.startsWith(p.replace(/:read$/, '') + ':')))) {
      this.#send({ id, error: 'Denied' })
      return
    }
    void this.#invoke(id, handlers[name], params.params)
  }

  async #invoke(id: number, handler: Handler, params: unknown) {
    try {
      const result = await handler(params, this.#stop.signal)
      this.#send({ id, result })
    } catch {
      this.#send({ id, error: 'Host request failed' })
    }
  }
}
