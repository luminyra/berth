import assert from 'node:assert/strict'
import test from 'node:test'
import { BerthClient, HttpError } from '@luminyra/berth'

const baseUrl = 'https://gateway.test/api/'
function recording(...responses) {
  const calls = []
  const fetch = async (url, init) => {
    calls.push({ url, ...init })
    return responses.shift() ?? Response.json({})
  }
  return { options: { baseUrl, fetch, accessToken: 'current' }, calls }
}

test('only the reviewed user methods are exposed', () => {
  assert.equal(Object.getOwnPropertyNames(BerthClient.prototype).length - 1, 22)
})

test('binds the HTTP path, body, credentials and abort signal', async () => {
  const { options, calls } = recording()
  const controller = new AbortController()
  const { signal } = controller
  const client = new BerthClient(options)
  await client.getPlugin({ pluginId: 'x/y' }, signal)
  assert.equal(calls[0].method, 'GET')
  assert.equal(calls[0].url, baseUrl + 'v1/plugins/x%2Fy')
  assert.deepEqual(calls[0].body && JSON.parse(calls[0].body), undefined)
  assert.equal(calls[0].headers.get('Authorization'), 'Bearer current')
  assert.equal(calls[0].credentials, 'omit')
  assert.equal(calls[0].redirect, 'error')

  let sent
  const stuck = new BerthClient({ ...options, fetch: (_, init) => new Promise((_, reject) => {
    sent = init.signal
    sent.addEventListener('abort', () => reject(sent.reason))
    controller.abort()
  }) })
  await assert.rejects(stuck.getPlugin({ pluginId: 'x/y' }, signal), { name: 'AbortError' })
  assert.ok(sent.aborted)
})

test('binds files, updates and submissions of content plugins', async () => {
  const { options, calls } = recording()
  const client = new BerthClient(options)
  await client.listPlugins({ runtime: 'RUNTIME_CONTENT', origin: 'ORIGIN_COMMUNITY', query: 'a b', pageSize: 20 })
  await client.readPluginFile({ pluginId: 'c-1', path: 'references/a b.md' })
  await client.updateInstall({ installId: 'i', version: 'latest', acceptScripts: true })
  await client.checkSubmission({ name: 'n', files: [{ path: 'SKILL.md', data: 'eA==' }] })
  await client.withdrawSubmission({ pluginId: 'c-1', version: '1.0.0' })
  assert.deepEqual(calls.map(call => [call.method, call.url.slice(baseUrl.length), call.body && JSON.parse(call.body)]), [
    ['GET', 'v1/plugins?runtime=RUNTIME_CONTENT&origin=ORIGIN_COMMUNITY&query=a+b&pageSize=20', undefined],
    ['GET', 'v1/plugins/c-1/file?path=references%2Fa+b.md', undefined],
    ['PATCH', 'v1/installs/i', { version: 'latest', acceptScripts: true }],
    ['POST', 'v1/publisher/submissions:check', { name: 'n', files: [{ path: 'SKILL.md', data: 'eA==' }] }],
    ['POST', 'v1/publisher/submissions/c-1/versions/1.0.0:withdraw', {}],
  ])
})

test('rejects service keys and reports HTTP errors', async () => {
  const options = { baseUrl: 'https://gateway.test',
    fetch: async () => Response.json({ code: 'DENIED' }, { status: 403 }) }
  for (const accessToken of ['sk_example', 'ward_sk_example', 'till_sk_example', 'parley_sk_example', 'berth_enroll_example', 'my-app_enroll_example']) {
    await assert.rejects(new BerthClient({ ...options, accessToken }).getPlugin({ pluginId: 'x/y' }), TypeError)
  }
  await assert.rejects(new BerthClient({ ...options, accessToken: 'user' }).getPlugin({ pluginId: 'x/y' }),
    error => error instanceof HttpError && error.status === 403 && error.code === 'DENIED')
})
