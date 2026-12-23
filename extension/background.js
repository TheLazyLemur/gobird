// Does what gobird asks, at the address that it wrote in address.js. Pages cannot see any of this.
const post = body => fetch(address, { method: 'POST', body: JSON.stringify(body) })
const run = async ({ id, op, tab, frame, code }) => {
  try {
    const result = op === 'frames' ? await browser.webNavigation.getAllFrames({ tabId: tab })
      : (await browser.tabs.executeScript(tab, { frameId: frame, code, runAt: 'document_start', matchAboutBlank: true }))[0]
    await post({ id, result })
  } catch (e) { await post({ id, error: String(e?.message ?? e) }).catch(() => {}) }
}
(async () => {
  for (;;) {
    try { for (const command of await (await post({})).json()) run(command) } catch { await new Promise(r => setTimeout(r, 200)) }
  }
})()
