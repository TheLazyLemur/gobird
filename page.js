// What gobird keeps in a page to work on it for the agent. Only the console can reach it, by a random name.
// BASE is where its numbers start, so that those of an earlier page are never valid in this one.
(BASE => {
  let last = BASE, typed = false
  const objects = new Map, groups = new Map, results = new Map, contexts = new Map
  const nodes = new Map, nodeIds = new WeakMap, frameIds = new WeakMap, documentIds = new WeakMap, contextIds = new WeakMap
  const idIn = (map, key) => { if (!map.has(key)) map.set(key, ++last); return map.get(key) }
  class Refusal { constructor(message) { this.message = message } }
  const refuse = message => { throw new Refusal(message) }

  // ---- values

  const tag = v => Object.prototype.toString.call(v).slice(8, -1)
  const isNode = v => { try { return typeof v.nodeType === 'number' && typeof v.nodeName === 'string' && typeof v.ownerDocument !== 'undefined' } catch { return false } }
  const keep = (v, group) => {
    const id = 'o' + ++last
    objects.set(id, v)
    if (group) groups.set(group, [...groups.get(group) ?? [], id])
    return id
  }
  const copy = (v, depth = 0) => {
    if (depth > 200) refuse('Object reference chain is too long')
    if (v === null || typeof v === 'string' || typeof v === 'boolean') return v
    if (typeof v === 'number') return Number.isFinite(v) ? v : null
    if (typeof v === 'bigint') refuse('Object couldn\'t be returned by value')
    if (typeof v !== 'object') return typeof v === 'function' ? {} : undefined
    if (Array.isArray(v)) return Array.from(v, x => copy(x, depth + 1) ?? null)
    if (isNode(v) || tag(v) === 'Window') return {}
    const out = {}
    for (const k of Object.keys(v)) { const c = copy(v[k], depth + 1); if (c !== undefined) out[k] = c }
    return out
  }
  const describeError = e => {
    const stack = String(e.stack ?? ''), head = String(e)
    return stack.includes(head) ? stack : head + (stack && '\n' + stack)
  }
  const remote = (v, byValue, group) => {
    const type = typeof v
    if (type === 'undefined') return { type }
    if (v === null) return { type: 'object', subtype: 'null', value: null }
    if (type === 'string' || type === 'boolean') return { type, value: v }
    if (type === 'number') {
      const odd = Object.is(v, -0) ? '-0' : Number.isFinite(v) ? '' : String(v)
      return odd ? { type, unserializableValue: odd, description: odd } : { type, value: v, description: String(v) }
    }
    if (type === 'bigint') return { type, unserializableValue: v + 'n', description: v + 'n' }
    if (byValue) return { type, value: copy(v) }
    const r = { type, objectId: keep(v, group) }
    if (type === 'symbol') return { ...r, description: String(v) }
    if (type === 'function') return { ...r, className: 'Function', description: String(v) }
    const name = tag(v)
    r.className = name
    try { r.className = v.constructor?.name || name } catch {}
    r.description = r.className
    if (isNode(v)) r.subtype = 'node'
    else if (Array.isArray(v)) { r.subtype = 'array'; r.description = `Array(${v.length})` }
    else if (name === 'Error' || name === 'DOMException') { r.subtype = 'error'; r.description = describeError(v) }
    else if (['Date', 'Map', 'Set', 'RegExp', 'Promise', 'WeakMap', 'WeakSet'].includes(name)) r.subtype = name.toLowerCase()
    return r
  }
  const failure = (e, group) => {
    if (e instanceof Refusal) return { refused: e.message }
    const exception = remote(e, false, group)
    return { result: exception, exceptionDetails: { exceptionId: ++last, text: 'Uncaught', lineNumber: 0, columnNumber: 0, exception } }
  }
  const settle = (seq, value) => {
    results.set(seq, JSON.stringify(value))
    for (const old of results.keys()) { if (results.size <= 200) break; if (results.get(old) !== null) results.delete(old) }
  }
  const object = id => objects.has(id) ? objects.get(id) : refuse('Could not find object with given id')

  // ---- frames, of which only those of the same origin can be reached

  const each = function* (root) { // all elements, also those in open shadow trees
    for (const e of root.querySelectorAll('*')) { yield e; if (e.shadowRoot) yield* each(e.shadowRoot) }
  }
  const inside = f => { try { return f.contentDocument && f.contentWindow } catch { return null } }
  const isFrame = e => e.localName === 'iframe' || e.localName === 'frame'
  const windows = function* (w = window) {
    yield w
    for (const e of each(w.document)) if (isFrame(e) && inside(e)) yield* windows(e.contentWindow)
  }
  const frameId = w => w === window ? 'top' : 'f' + idIn(frameIds, w)
  const frame = id => {
    if (!id || id === 'top') return window
    for (const w of windows()) if (frameId(w) === id) return w
    refuse('No frame for given id found')
  }
  const contextOf = w => {
    const id = idIn(contextIds, w.document)
    contexts.set(id, [w, w.document])
    return id
  }
  const world = id => {
    if (!id) return window
    const [w, d] = contexts.get(id) ?? []
    let same = false
    try { same = w && w.document === d } catch {}
    return same ? w : refuse('Cannot find context with specified id')
  }
  const childAt = (w, i) => { for (const e of each(w.document)) if (isFrame(e) && e.contentWindow === w[i]) return e }
  // The iframe element at a place, and the place of one: which among the frames of each window on the way.
  const owner = path => {
    let w = window, e
    for (const i of path) { e = childAt(w, i); if (!e) refuse('No frame for given id found'); w = e.contentWindow }
    return e
  }
  const placeOf = e => {
    const path = []
    for (let w = e.ownerDocument.defaultView, at = e.contentWindow; ; at = w, w = w.parent) {
      for (let i = 0; i < w.length; i++) if (w[i] === at) { path.unshift(i); break }
      if (w === window) return path
    }
  }
  const tree = (w = window, parentId) => {
    const childFrames = []
    for (const e of each(w.document)) if (isFrame(e) && inside(e)) childFrames.push(tree(e.contentWindow, frameId(w)))
    return {
      frame: {
        id: frameId(w), parentId, loaderId: 'd' + idIn(documentIds, w.document), name: w.name, url: w.location.href,
        securityOrigin: w.location.origin, mimeType: w.document.contentType,
      }, childFrames,
    }
  }
  const offset = w => { // of a frame in the page
    let x = 0, y = 0
    while (w !== window) {
      const e = w.frameElement, r = e.getBoundingClientRect(), s = e.ownerDocument.defaultView.getComputedStyle(e)
      x += r.x + e.clientLeft + parseFloat(s.paddingLeft)
      y += r.y + e.clientTop + parseFloat(s.paddingTop)
      w = w.parent
    }
    return [x, y]
  }

  const cornerOf = e => {
    const [x, y] = offset(e.ownerDocument.defaultView), r = e.getBoundingClientRect(), s = e.ownerDocument.defaultView.getComputedStyle(e)
    return [x + r.x + e.clientLeft + parseFloat(s.paddingLeft), y + r.y + e.clientTop + parseFloat(s.paddingTop)]
  }

  // ---- nodes

  const nodeId = n => { const id = idIn(nodeIds, n); if (!nodes.has(id)) nodes.set(id, new WeakRef(n)); return id }
  const node = ({ backendNodeId, nodeId: id, objectId }) => {
    const n = objectId ? object(objectId) : nodes.get(backendNodeId || id)?.deref()
    if (!n) refuse('No node with given id found')
    if (!isNode(n)) refuse('Object id doesn\'t reference a Node')
    return n
  }
  const elementOf = n => n.nodeType === 1 ? n : n.parentElement ?? n.getRootNode().host
  const rectOf = n => {
    if (n.nodeType === 1) return n.getBoundingClientRect()
    const r = n.ownerDocument.createRange()
    r.selectNodeContents(n)
    return r.getBoundingClientRect()
  }
  const describe = n => {
    const out = {
      nodeId: 0, backendNodeId: nodeId(n), nodeType: n.nodeType, nodeName: n.nodeName, localName: n.localName ?? '',
      nodeValue: n.nodeValue ?? '', childNodeCount: n.childNodes.length,
    }
    if (n.nodeType === 1) {
      out.attributes = [...n.attributes].flatMap(a => [a.name, a.value])
      if (isFrame(n) && inside(n)) out.frameId = frameId(n.contentWindow)
      else if (isFrame(n) && n.contentWindow) out.place = placeOf(n)
    }
    return out
  }
  const box = n => {
    const e = n.nodeType === 1 ? n : elementOf(n), r = rectOf(n)
    if (!r.width && !r.height && !e.getClientRects().length) refuse('Could not compute box model.')
    const w = e.ownerDocument.defaultView, [dx, dy] = offset(w), s = w.getComputedStyle(e)
    const at = (...names) => {
      const [t, rt, b, l] = ['Top', 'Right', 'Bottom', 'Left'].map(side => names.reduce((sum, [n, sign]) =>
        sum + sign * (parseFloat(s[n === 'border' ? `border${side}Width` : n + side]) || 0), 0))
      const x1 = r.left + l + dx, y1 = r.top + t + dy, x2 = r.right - rt + dx, y2 = r.bottom - b + dy
      return [x1, y1, x2, y1, x2, y2, x1, y2]
    }
    return {
      content: at(['border', 1], ['padding', 1]), padding: at(['border', 1]), border: at(), margin: at(['margin', -1]),
      width: Math.round(r.width), height: Math.round(r.height),
    }
  }
  const reveal = n => {
    const e = elementOf(n)
    if (!e.isConnected) refuse('Node is detached from document')
    // Not with scrollIntoView, as pages can replace that, and it does not reach around an iframe here.
    for (let w = e.ownerDocument.defaultView, at = e; ; at = w.frameElement, w = w.parent) {
      const root = w.document.scrollingElement ?? w.document.documentElement
      const bring = (scroller, top, left, bottom, right) => {
        const r = at.getBoundingClientRect()
        const down = r.top < top || r.bottom > bottom ? (r.top + r.bottom - top - bottom) / 2 : 0
        const across = r.left < left || r.right > right ? r.left - left : 0
        if (down || across) (scroller === root ? w : scroller).scrollTo({ top: scroller.scrollTop + down, left: scroller.scrollLeft + across, behavior: 'instant' })
      }
      for (let a = at.parentElement ?? at.getRootNode().host; a && a !== root && a !== w.document.body; a = a.parentElement ?? a.getRootNode().host) {
        if (a.scrollHeight <= a.clientHeight && a.scrollWidth <= a.clientWidth) continue
        const s = w.getComputedStyle(a)
        if (s.overflowX === 'visible' && s.overflowY === 'visible') continue
        const r = a.getBoundingClientRect()
        bring(a, r.top + a.clientTop, r.left + a.clientLeft, r.top + a.clientTop + a.clientHeight, r.left + a.clientLeft + a.clientWidth)
      }
      bring(root, 0, 0, w.innerHeight, w.innerWidth)
      if (w === window) break
    }
  }

  // ---- roles and names, as screen readers get them

  const inputRoles = {
    button: 'button', submit: 'button', reset: 'button', image: 'button', checkbox: 'checkbox', radio: 'radio', range: 'slider',
    number: 'spinbutton', search: 'searchbox', file: 'button', color: 'ColorWell', date: 'Date', hidden: '',
  }
  const tagRoles = {
    article: 'article', aside: 'complementary', blockquote: 'blockquote', button: 'button', canvas: 'canvas', caption: 'caption', code: 'code',
    datalist: 'listbox', dd: 'definition', details: 'group', dialog: 'dialog', dt: 'term', em: 'emphasis', fieldset: 'group', figcaption: 'caption',
    figure: 'figure', h1: 'heading', h2: 'heading', h3: 'heading', h4: 'heading', h5: 'heading', h6: 'heading', hr: 'separator', iframe: 'iframe',
    frame: 'iframe', img: 'image', legend: 'legend', li: 'listitem', main: 'main', math: 'math', menu: 'list', meter: 'meter', nav: 'navigation', ol: 'list',
    optgroup: 'group', option: 'option', output: 'status', p: 'paragraph', progress: 'progressbar', search: 'search', strong: 'strong',
    summary: 'button', svg: 'image', table: 'table', tbody: 'rowgroup', td: 'cell', textarea: 'textbox', tfoot: 'rowgroup', th: 'columnheader',
    thead: 'rowgroup', time: 'time', tr: 'row', ul: 'list', video: 'video', audio: 'audio', label: 'LabelText',
  }
  const roleOf = e => {
    const given = e.getAttribute('role')?.trim().split(/\s+/)[0]
    if (given === 'img') return 'image'
    if (given && given !== 'presentation' && given !== 'none') return given
    switch (e.localName) {
      case 'a': case 'area': return e.hasAttribute('href') ? 'link' : 'generic'
      case 'input': return e.hasAttribute('list') ? 'combobox' : inputRoles[e.type] ?? 'textbox'
      case 'select': return e.multiple || e.size > 1 ? 'listbox' : 'combobox'
      case 'section': return e.hasAttribute('aria-label') || e.hasAttribute('aria-labelledby') ? 'region' : 'generic'
      case 'form': return e.hasAttribute('aria-label') || e.hasAttribute('aria-labelledby') || e.hasAttribute('name') ? 'form' : 'generic'
      case 'header': return e.closest('article,aside,main,nav,section') ? 'generic' : 'banner'
      case 'footer': return e.closest('article,aside,main,nav,section') ? 'generic' : 'contentinfo'
    }
    if (e.isContentEditable && !e.parentElement?.isContentEditable) return 'textbox'
    return tagRoles[e.localName] ?? 'generic'
  }
  const fromContent = new Set(['button', 'cell', 'checkbox', 'columnheader', 'gridcell', 'heading', 'link', 'menuitem', 'menuitemcheckbox',
    'menuitemradio', 'option', 'radio', 'row', 'rowheader', 'switch', 'tab', 'tooltip', 'treeitem', 'LabelText', 'legend', 'caption'])
  const styleOf = e => e.ownerDocument.defaultView.getComputedStyle(e)
  const hidden = e => { const s = styleOf(e); return s.display === 'none' || s.visibility === 'hidden' || s.visibility === 'collapse' }
  const childrenOf = n => {
    if (n.localName === 'slot') { const given = n.assignedNodes({ flatten: true }); if (given.length) return given }
    return n.shadowRoot ? n.shadowRoot.childNodes : n.childNodes
  }
  const tidy = s => (s ?? '').replace(/\s+/g, ' ').trim()
  const contentName = (e, seen) => {
    let out = ''
    for (const n of childrenOf(e)) {
      if (n.nodeType === 3) out += n.data
      else if (n.nodeType === 1 && !['script', 'style', 'noscript', 'template'].includes(n.localName) && n.getAttribute('aria-hidden') !== 'true' && !hidden(n)) {
        const inline = styleOf(n).display.startsWith('inline')
        out += (inline ? '' : ' ') + nameOf(n, seen, true) + (inline ? '' : ' ')
      }
    }
    return tidy(out)
  }
  const nameOf = (e, seen = new Set, nested = false) => {
    if (seen.has(e)) return ''
    seen.add(e)
    const by = e.getAttribute('aria-labelledby')
    if (by && !nested) {
      const name = tidy(by.split(/\s+/).map(id => e.getRootNode().getElementById?.(id)).filter(Boolean).map(x => nameOf(x, seen, true)).join(' '))
      if (name) return name
    }
    const label = tidy(e.getAttribute('aria-label'))
    if (label) return label
    const role = roleOf(e)
    if (e.labels?.length) {
      const name = tidy([...e.labels].map(l => contentName(l, seen)).join(' '))
      if (name) return name
    }
    if (e.localName === 'input' && ['button', 'submit', 'reset'].includes(e.type)) return tidy(e.value) || { submit: 'Submit', reset: 'Reset' }[e.type] || ''
    if (e.localName === 'input' && e.type === 'file') return 'Choose File'
    if (['img', 'area'].includes(e.localName) || e.localName === 'input' && e.type === 'image') { const alt = tidy(e.alt); if (alt) return alt }
    if (e.localName === 'svg') { const t = tidy(e.querySelector('title')?.textContent); if (t) return t }
    const part = { fieldset: 'legend', table: 'caption', figure: 'figcaption' }[e.localName]
    if (part) { const t = tidy(e.querySelector(':scope > ' + part)?.textContent); if (t) return t }
    if (nested && (e.localName === 'input' || e.localName === 'textarea') && e.type !== 'password') return tidy(e.value)
    if (nested || fromContent.has(role)) { const t = contentName(e, seen); if (t) return t }
    return tidy(e.getAttribute('title') || e.getAttribute('placeholder'))
  }
  const accessible = w => {
    const out = [], add = (n, role, name, ignored) => out.push({
      nodeId: String(nodeId(n)), backendDOMNodeId: nodeId(n), ignored, role: { type: 'role', value: role }, name: { type: 'computedString', value: name }, childIds: [],
    })
    const walk = n => {
      if (n.nodeType === 3) return void (tidy(n.data) && add(n, 'StaticText', tidy(n.data), false))
      if (n.nodeType !== 1 || ['script', 'style', 'noscript', 'template', 'head'].includes(n.localName) || n.getAttribute('aria-hidden') === 'true') return
      const s = styleOf(n)
      if (s.display === 'none') return
      const role = roleOf(n)
      if (s.visibility === 'visible') add(n, role === 'iframe' ? 'Iframe' : role, role === 'generic' && !n.hasAttribute('aria-label') ? '' : nameOf(n), role === '')
      for (const c of childrenOf(n)) walk(c)
    }
    add(w.document, 'RootWebArea', w.document.title, false)
    if (w.document.documentElement) walk(w.document.documentElement)
    return out
  }

  // ---- the page as text

  const interactive = new Set(['button', 'link', 'textbox', 'searchbox', 'checkbox', 'radio', 'combobox', 'listbox', 'option', 'menuitem',
    'menuitemcheckbox', 'menuitemradio', 'tab', 'treeitem', 'slider', 'spinbutton', 'switch', 'iframe', 'ColorWell', 'Date', 'canvas', 'video', 'audio'])
  const printed = { generic: 'container', LabelText: 'label', ColorWell: 'color', Date: 'date' }
  const acts = (e, role) => interactive.has(role) || e.hasAttribute('onclick') || e.hasAttribute('tabindex') && e.tabIndex >= 0
    || role === 'generic' && styleOf(e).cursor === 'pointer' && !(e.parentElement && styleOf(e.parentElement).cursor === 'pointer')
  const snapshot = ({ scope, root, interactiveOnly, maxResultLength, clip }) => {
    const [left, top, right, bottom] = clip ?? [0, 0, window.innerWidth, window.innerHeight]
    const refs = [], outside = [], counts = new Map, ids = new Map
    for (const w of windows()) for (const e of each(w.document)) {
      if (e.id) ids.set(e.id, (ids.get(e.id) ?? 0) + 1)
      const role = roleOf(e)
      if (role === 'generic' || e.getAttribute('aria-hidden') === 'true' || styleOf(e).display === 'none') continue
      const key = role + ' ' + nameOf(e)
      counts.set(key, (counts.get(key) ?? 0) + 1)
    }
    const quoted = s => JSON.stringify(s)
    const address = e => typeof e.href !== 'string' ? '' : e.origin === e.ownerDocument.location.origin ? e.href.slice(e.origin.length) : e.href
    const links = [...document.querySelectorAll('a[href]')].map(a => a.href)
    const locator = (e, role, name) => {
      const href = role === 'link' && address(e)
      if (href && href.length > 1 && !/[\s\],]/.test(href) && links.filter(l => l.includes(href)).length === 1) return 'href:' + href
      if (name && !/["\\\]]/.test(name) && name.length <= 80 && role !== 'generic' && counts.get(role + ' ' + name) === 1) return `role:${role}[name="${name}"]`
      if (e.id && ids.get(e.id) === 1 && /^[A-Za-z][\w-]*$/.test(e.id)) return 'css:#' + e.id
    }
    const visibleIn = (r, w) => scope !== 'only_within_viewport' || (() => {
      const [dx, dy] = offset(w)
      let l = r.left + dx, t = r.top + dy, rt = r.right + dx, b = r.bottom + dy
      for (let f = w; f !== window; f = f.parent) {
        const [fx, fy] = offset(f)
        l = Math.max(l, fx); t = Math.max(t, fy); rt = Math.min(rt, fx + f.innerWidth); b = Math.min(b, fy + f.innerHeight)
      }
      return b > top && rt > left && t < bottom && l < right && b >= t && rt >= l
    })()
    const describeElement = (e, role, name) => {
      let line = printed[role] ?? role
      if (name) line += ' ' + quoted(name)
      const more = []
      if (acts(e, role)) {
        const id = nodeId(e), loc = locator(e, role, name), ref = { refId: id, backendNodeId: id, role, name }
        const w = e.ownerDocument.defaultView
        if (w !== window) ref.frameId = frameId(w)
        if (loc) ref.loc = loc
        refs.push(ref)
        more.push('ref=' + id)
        if (loc) more.push('loc=' + loc)
      }
      const state = (is, text) => is && more.push(text)
      if (role === 'heading') state(true, 'level=' + (e.getAttribute('aria-level') ?? e.localName[1] ?? 2))
      if (role === 'link' && e.href) state(true, 'url=' + address(e).slice(0, 200))
      if (e.type === 'password') state(e.value, 'filled')
      else if ((e.localName === 'input' || e.localName === 'textarea') && ['textbox', 'searchbox', 'spinbutton', 'slider', 'combobox', 'Date', 'ColorWell'].includes(role)) state(e.value, 'value=' + quoted(e.value))
      else if (e.localName === 'select') state(true, 'value=' + quoted(tidy([...e.selectedOptions].map(o => o.label).join(', '))))
      state(e.checked && (role === 'checkbox' || role === 'radio' || role === 'switch') || e.getAttribute('aria-checked') === 'true', 'checked')
      state(e.getAttribute('aria-selected') === 'true' || role === 'option' && e.selected, 'selected')
      const expanded = e.getAttribute('aria-expanded') ?? (e.localName === 'summary' ? String(!!e.parentElement?.open) : null)
      state(expanded === 'true', 'expanded')
      state(expanded === 'false', 'collapsed')
      state(e.getAttribute('aria-pressed') === 'true', 'pressed')
      state(e.disabled || e.getAttribute('aria-disabled') === 'true', 'disabled')
      state(e.readOnly && e.type !== 'checkbox', 'readonly')
      state(e.required, 'required')
      state(e.ownerDocument.activeElement === e && e !== e.ownerDocument.body, 'focused')
      return more.length ? `${line} [${more.join(', ')}]` : line
    }
    const render = (n, depth, out) => {
      const pad = '  '.repeat(depth)
      if (n.nodeType === 3) {
        const text = tidy(n.data)
        if (text && !interactiveOnly && visibleIn(rectOf(n), n.ownerDocument.defaultView)) out.push(`${pad}text ${quoted(text)}`)
        return
      }
      if (n.nodeType !== 1 || ['script', 'style', 'noscript', 'template', 'head'].includes(n.localName) || n.getAttribute('aria-hidden') === 'true') return
      const s = styleOf(n)
      if (s.display === 'none') return
      const role = roleOf(n)
      if (role === '') return
      const w = n.ownerDocument.defaultView, shows = s.visibility === 'visible' && (s.display === 'contents' || visibleIn(n.getBoundingClientRect(), w))
      const name = role === 'generic' || role === 'paragraph' || role === 'LabelText' ? tidy(n.getAttribute('aria-label')) : nameOf(n)
      const below = []
      if (n.localName === 'select' && role === 'combobox') { // its options are seen only when it is open
        for (const o of n.options) below.push(`${pad}  option ${quoted(tidy(o.label))}${o.selected ? ' [selected]' : ''}`)
        if (below.length > 30) below.splice(30, Infinity, `${pad}  text ${quoted(`${n.options.length - 30} more options`)}`)
      } else if (n.localName !== 'svg') {
        for (const c of childrenOf(n)) render(c, depth + 1, below)
        if (isFrame(n) && shows && inside(n)?.document.documentElement) {
          below.push(`${pad}  root`)
          render(n.contentDocument.documentElement, depth + 2, below)
        } else if (isFrame(n) && shows && !inside(n) && n.contentWindow) { // gobird puts it in
          const [x, y] = cornerOf(n)
          below.push('\x01' + outside.length)
          outside.push({ path: placeOf(n), pad: depth + 1, clip: [Math.max(0, left - x), Math.max(0, top - y), Math.min(n.clientWidth, right - x), Math.min(n.clientHeight, bottom - y)] })
        }
      }
      if (!shows && !below.length) return
      const saysIt = name && below.every(l => l[0] !== '\x01' && l.trimStart().startsWith('text ')) && tidy(below.map(l => JSON.parse(l.trimStart().slice(5))).join(' ')) === name
      if (shows || !acts(n, role)) {
        if (!interactiveOnly || acts(n, role) || below.length) out.push(pad + describeElement(n, role, name))
      }
      if (!saysIt) for (const line of below) out.push(line)
    }
    const out = []
    if (scope === 'subtree') {
      const n = node({ backendNodeId: root })
      if (!n.isConnected) refuse('No node with given id found')
      render(n, 0, out)
    } else {
      out.push('root')
      if (document.documentElement) render(document.documentElement, 1, out)
    }
    let content = out.join('\n')
    if (maxResultLength > 0 && content.length > maxResultLength) content = content.slice(0, maxResultLength)
    return { content, refs, outside }
  }

  // ---- file inputs

  let clicked
  const watch = w => w.addEventListener('click', e => { const t = e.composedPath()[0]; if (t?.localName === 'input' && t.type === 'file') clicked = t }, true)
  watch(window)
  const chooser = () => {
    const all = []
    for (const w of windows()) for (const e of each(w.document)) if (e.localName === 'input' && e.type === 'file') all.push(e)
    const e = clicked ?? all.find(e => e === e.ownerDocument.activeElement) ?? (all.length === 1 ? all[0] : null)
    clicked = undefined
    return e ? { backendNodeId: nodeId(e), frameId: frameId(e.ownerDocument.defaultView) } : {}
  }
  const setFiles = (n, files) => {
    if (n.localName !== 'input' || n.type !== 'file') refuse('Node is not a file input element')
    if (files.length > 1 && !n.multiple) refuse('Non-multiple file input can only accept single file')
    const w = n.ownerDocument.defaultView, data = new w.DataTransfer
    for (const f of files) data.items.add(new w.File([Uint8Array.from(atob(f.data), c => c.charCodeAt(0))], f.name, { type: f.type, lastModified: f.modified }))
    n.files = data.files
    for (const kind of ['input', 'change']) n.dispatchEvent(new w.Event(kind, { bubbles: true, composed: kind === 'input' }))
  }

  return {
    base: BASE,
    // Waits until what is around a point stops scrolling.
    still: async (x, y) => {
      const around = []
      for (let w = window, e = document.elementFromPoint(x, y); ; ) {
        around.push(w.document.scrollingElement)
        const frame = e && isFrame(e) && inside(e)
        for (let a = e; a; a = a.parentElement ?? a.getRootNode()?.host) around.push(a)
        if (!frame) break
        const r = e.getBoundingClientRect(); x -= r.left; y -= r.top; w = frame; e = w.document.elementFromPoint(x, y)
      }
      const places = () => around.map(a => a && a.scrollTop + ',' + a.scrollLeft).join()
      for (let last = places(), same = 0, n = 0; same < 4 && n < 60; n++) {
        await new Promise(r => setTimeout(r, 10))
        const now = places(); same = now === last ? same + 1 : 0; last = now
      }
    },
    revealFrame: n => { if (isNode(n) && n.isConnected && n.ownerDocument && n.ownerDocument !== document) reveal(n); return n },
    typed: () => typed,
    // Puts text in an editor, and is false if the engine can do that well enough itself.
    insert: text => {
      let w = window, e = document.activeElement
      while (e && (e.shadowRoot?.activeElement || e.localName === 'iframe' && inside(e)?.document.activeElement)) {
        if (e.localName === 'iframe') { w = inside(e); e = w.document.activeElement } else e = e.shadowRoot.activeElement
      }
      if (!e?.isContentEditable) {
        typed = false
        w.addEventListener('input', () => { typed = true }, { capture: true, once: true })
        return false
      }
      const before = new w.InputEvent('beforeinput', { inputType: 'insertText', data: text, bubbles: true, cancelable: true, composed: true })
      return !e.dispatchEvent(before) || w.document.execCommand('insertText', false, text)
    },
    window: world, object, node, frame, owner, cornerOf, frameId, contextOf, tree, describe, box, reveal, snapshot, accessible, chooser, setFiles, nodeId,
    arguments: list => (list ?? []).map(a => a.objectId ? object(a.objectId) : 'unserializableValue' in a
      ? a.unserializableValue.endsWith('n') ? BigInt(a.unserializableValue.slice(0, -1)) : Number(a.unserializableValue) : a.value),
    release: id => void objects.delete(id),
    releaseGroup: name => { for (const id of groups.get(name) ?? []) objects.delete(id); groups.delete(name) },
    properties: v => ({
      result: Object.entries(Object.getOwnPropertyDescriptors(v)).map(([name, d]) => ({
        name, enumerable: d.enumerable, configurable: d.configurable, isOwn: true, ...'value' in d ? { writable: d.writable, value: remote(d.value) } : {},
      })),
    }),
    // run answers with its number, as answers can get lost or mixed up when the page is busy.
    run: (seq, { byValue, wait, group, plain }, code) => {
      let r, waits = false
      try {
        const v = code()
        if (wait && v !== null && typeof v === 'object' && typeof v.then === 'function') {
          waits = true
          results.set(seq, null)
          const done = x => { let out; try { out = { result: remote(x, byValue, group) } } catch (e) { out = failure(e, group) } settle(seq, out) }
          v.then(done, e => settle(seq, failure(e, group)))
        } else r = plain ? { plain: v } : { result: remote(v, byValue, group) }
      } catch (e) { r = failure(e, group) }
      if (!waits) settle(seq, r)
      return seq + ' ' + (waits ? '' : results.get(seq))
    },
    fetch: seq => seq + ' ' + (results.has(seq) ? results.get(seq) ?? '' : '{"refused":"SyntaxError: the engine cannot parse this code"}'),
  }
})(BASE)
