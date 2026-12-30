import assert from 'node:assert/strict'
import test from 'node:test'
import { BerthHost } from '../dist/index.js'

const settings = { installId: 'i', pageId: 'p', pageOrigin: 'https://pages.test', bridgeOrigin: 'https://api.test' }
const grant = { url: 'https://pages.test/v/plugin/1/sub/page.html', token: 'short', bridgeUrl: 'https://api.test/v1/bridge',
  permissions: ['notes:read'], expireTime: new Date(Date.now() + 300000).toISOString() }

async function fixture(t, options = {}, openPage = async () => grant) {
  const messages = []
  globalThis.window = new EventTarget()
  let host
  t.after(() => {
    host?.close()
    delete globalThis.window
  })
  const frame = Object.assign(new EventTarget(), {
    contentWindow: { postMessage(data) { messages.push(data) } },
    setAttribute(k, v) { this[k] = v }, hasAttribute(k) { return Object.hasOwn(this, k) }, removeAttribute(k) { delete this[k] },
  })
  host = await BerthHost.open({ openPage }, frame, { ...settings, ...options })
  function call(method, params, id = 1, source = frame.contentWindow, origin = 'null') {
    window.dispatchEvent(Object.assign(new Event('message'), { source, origin, data: { berth: 1, method, params, id } }))
  }
  return { frame, messages, host, call }
}

test('only the chosen sandbox receives a short token and only after load', async t => {
  const { frame, messages, call } = await fixture(t)
  assert.equal(frame.sandbox, 'allow-scripts allow-forms allow-popups')
  call('hello', {}, 1, {})
  call('hello', {}, 1, frame.contentWindow, 'https://other.test')
  call('hello', {}, 3)
  assert.equal(messages.length, 0)
  frame.dispatchEvent(new Event('load'))
  assert.equal(messages.length, 1)
  assert.equal(messages[0].id, 3)
  assert.equal(messages[0].result.token, 'short')
  assert.equal(messages[0].result.bridge_url, grant.bridgeUrl)
  frame.dispatchEvent(new Event('load'))
  call('hello')
  assert.equal(messages.length, 1)
  assert.equal(frame.src, undefined)
})

test('host checks declared reads and exact action names and suppresses errors', async t => {
  const { frame, messages, call } = await fixture(t, {
    reads: { 'notes:list': () => ['entry'], 'other': assert.fail },
    actions: { open: () => { throw Error('secret') } },
  })
  frame.dispatchEvent(new Event('load'))
  call('hello')
  call('read', { name: 'other' }, 2)
  call('action', { name: 'toString' }, 3)
  call('action', { name: 'open' }, 4)
  call('read', { name: 'notes:list' }, 5)
  await Promise.resolve()
  assert.deepEqual(messages.slice(1).map(m => m.error ?? m.result), ['Denied', 'Denied', 'Host request failed', ['entry']])
})

test('renewal coalesces calls, sends the rotated token and closes on permission drift', async t => {
  let calls = 0
  const { host, frame, call, messages } = await fixture(t, {}, async () => {
    if (++calls === 3) return { ...grant, permissions: ['more'] }
    return { ...grant, token: 'short-' + calls }
  })
  frame.dispatchEvent(new Event('load'))
  call('hello')
  await Promise.all([host.renew(), host.renew()])
  assert.equal(calls, 2)
  assert.deepEqual(messages.at(-1), { berth: 1, event: 'token', data: { token: 'short-2' } })
  await assert.rejects(host.renew(), /permissions changed/)
  await assert.rejects(host.renew(), { name: 'AbortError' })
  assert.equal(frame.src, undefined)
})

test('reject untrusted, expired or service grants', async t => {
  for (const bad of [{ url: 'https://other.test/v/p/1/file' }, { bridgeUrl: 'https://api.test/untrusted' },
    { expireTime: '2000-01-01' }, { token: 'ward_sk_bad' }]) {
    await assert.rejects(fixture(t, {}, async () => ({ ...grant, ...bad })), /Untrusted|Invalid/)
  }
})
