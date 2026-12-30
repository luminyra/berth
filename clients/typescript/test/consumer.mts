import { BerthClient, type HttpOptions } from '@luminyra/berth'

declare const options: HttpOptions
new BerthClient(options).getPlugin({ pluginId: 'example' })
// @ts-expect-error Outside the typed user API.
new BerthClient(options).getPlugin({})

import { BerthHost } from '@luminyra/berth'
const page = await BerthHost.open(new BerthClient(options), document.createElement('iframe'), {
  installId: 'i', pageId: 'p', pageOrigin: 'https://pages.test', bridgeOrigin: 'https://api.test',
  reads: { 'notes:list': async (input, signal) => [] },
})
page.close()
