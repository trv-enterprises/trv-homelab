'use strict'
const $ = id => document.getElementById(id)
const log = $('log'), status = $('status'), text = $('text')
let epoch = 0, since = 0, busy = false, busySince = 0, offline = false, notice = ''

// The model's text is only ever placed as text, never as HTML.
function el(tag, cls, content) {
  const e = document.createElement(tag)
  if (cls) e.className = cls
  if (content !== undefined) e.textContent = content
  return e
}
function inline(parent, s) {
  const re = /`([^`]+)`|\*\*(.+?)\*\*/g
  let last = 0, m
  while ((m = re.exec(s))) {
    parent.append(s.slice(last, m.index))
    if (m[1] !== undefined) parent.append(el('code', '', m[1]))
    else { const b = el('strong'); inline(b, m[2]); parent.append(b) }
    last = re.lastIndex
  }
  parent.append(s.slice(last))
  return parent
}
const cells = l => l.trim().replace(/^\||\|$/g, '').split('|').map(c => c.trim())
const isRule = l => l !== undefined && /^\s*\|?[\s:|-]*-[\s:|-]*$/.test(l) && l.includes('|')
function markdown(src) {
  const out = el('div', 'answer'), lines = src.split('\n')
  let para = null, list = null
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]
    let m
    if (/^\s*```/.test(l)) {
      const code = []
      while (++i < lines.length && !/^\s*```/.test(lines[i])) code.push(lines[i])
      const pre = el('pre'); pre.append(el('code', '', code.join('\n'))); out.append(pre)
      para = list = null
    } else if (l.includes('|') && isRule(lines[i + 1])) {
      const wrap = el('div', 'scroll'), table = el('table'), head = el('tr')
      for (const c of cells(l)) head.append(inline(el('th'), c))
      table.append(head); i++
      while (i + 1 < lines.length && lines[i + 1].includes('|')) {
        const row = el('tr')
        for (const c of cells(lines[++i])) row.append(inline(el('td'), c))
        table.append(row)
      }
      wrap.append(table); out.append(wrap); para = list = null
    } else if ((m = /^#{1,6}\s+(.*)/.exec(l))) {
      out.append(inline(el('h3'), m[1])); para = list = null
    } else if ((m = /^\s*(?:([-*])|(\d+)[.)])\s+(.*)/.exec(l))) {
      const tag = m[1] ? 'UL' : 'OL'
      if (!list || list.tagName !== tag) { list = el(tag); if (m[2]) list.start = +m[2]; out.append(list) }
      list.append(inline(el('li'), m[3])); para = null
    } else if (!l.trim()) {
      para = null
    } else if (para) {
      para.append(el('br')); inline(para, l)
    } else {
      para = inline(el('p'), l); out.append(para); list = null
    }
  }
  return out
}

function show(ev) {
  $('empty').hidden = true
  log.append(ev.kind === 'answer' ? markdown(ev.text) : el('div', ev.kind, ev.text))
}
function paint() {
  $('send').hidden = busy; $('stop').hidden = !busy; $('new').disabled = busy
  let s = ''
  if (offline) s = 'Not connected to the helper. Trying again…'
  else if (notice) s = notice
  else if (busy) s = `Working… ${Math.round((Date.now() - busySince) / 1000)} s`
  status.className = offline || notice ? 'error' : ''
  status.textContent = s; status.hidden = !s
}
setInterval(() => { if (busy) paint() }, 1000)

async function listen() {
  for (;;) {
    try {
      const r = await fetch(`events?epoch=${epoch}&since=${since}&busy=${busy}`)
      if (!r.ok) throw new Error(r.status)
      const d = await r.json()
      const atEnd = log.scrollHeight - log.scrollTop - log.clientHeight < 80
      if (d.epoch !== epoch || d.since !== since) {
        for (const n of [...log.children]) if (n.id !== 'empty') n.remove()
        $('empty').hidden = false; epoch = d.epoch
      }
      d.events.forEach(show)
      since = d.since + d.events.length
      if (d.busy && !busy) busySince = Date.now()
      busy = d.busy; offline = false; paint()
      if (atEnd && d.events.length) log.scrollTop = log.scrollHeight
    } catch {
      offline = true; paint()
      await new Promise(r => setTimeout(r, 2000))
    }
  }
}
async function post(path, body) {
  notice = ''
  try {
    const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}) })
    if (!r.ok) notice = await r.text()
    paint()
    return r.ok
  } catch {
    notice = 'The message did not reach the helper.'; paint()
    return false
  }
}
function fit() { text.style.height = 'auto'; text.style.height = text.scrollHeight + 2 + 'px' }
text.addEventListener('input', fit)
text.addEventListener('keydown', e => {
  // On a phone, Enter makes a new line; the button sends.
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && matchMedia('(pointer: fine)').matches) {
    e.preventDefault(); $('form').requestSubmit()
  }
})
$('form').addEventListener('submit', async e => {
  e.preventDefault()
  const t = text.value.trim()
  if (!t || busy) return
  log.scrollTop = log.scrollHeight
  if (await post('send', { text: t })) { text.value = ''; fit() }
})
$('stop').addEventListener('click', () => post('stop'))
$('new').addEventListener('click', () => post('new'))
$('memory').addEventListener('click', async () => {
  try {
    const r = await fetch('memory')
    $('dialogText').textContent = r.ok ? (await r.json()).text : await r.text()
  } catch { $('dialogText').textContent = 'Not connected to the helper.' }
  $('dialog').showModal()
})
function when(iso) {
  const d = new Date(iso)
  return isNaN(d) ? '' : d.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })
}
async function listChats() {
  const list = $('chatsList'), note = $('chatsNote')
  const say = s => { note.textContent = s; note.hidden = !s }
  let d
  try {
    const r = await fetch('chats')
    if (!r.ok) throw new Error(await r.text())
    d = await r.json()
  } catch (e) { list.replaceChildren(); say(e.message || 'Not connected to the helper.'); return }
  say(d.chats.length ? '' : 'No saved chats yet. A chat is saved after the first answer.')
  list.replaceChildren(...d.chats.map(c => {
    const li = el('li'), open = el('button', 'open'), del = el('button', 'delete', 'Delete')
    open.type = del.type = 'button'
    open.append(el('span', '', c.title || '(no title)'), el('small', '', when(c.updated) + (c.id === d.current ? ' · on screen now' : '')))
    open.addEventListener('click', async () => {
      if (c.id === d.current || await post('open', { id: c.id })) { $('chatsDialog').close(); log.scrollTop = log.scrollHeight } else say(notice)
    })
    del.setAttribute('aria-label', 'Delete chat: ' + c.title)
    del.addEventListener('click', async () => {
      if (!del.classList.contains('sure')) {
        del.classList.add('sure'); del.textContent = 'Really delete?'
        setTimeout(() => { del.classList.remove('sure'); del.textContent = 'Delete' }, 4000)
      } else if (await post('delete', { id: c.id })) listChats()
      else say(notice)
    })
    li.append(open, del)
    return li
  }))
}
$('chats').addEventListener('click', () => { $('chatsDialog').showModal(); listChats() })
$('chatsClose').addEventListener('click', () => $('chatsDialog').close())
$('close').addEventListener('click', () => $('dialog').close())
// Several helpers can run side by side, each with its own ComfyUI. Until the
// server has said which one this is, the link stays dead rather than wrong.
async function about() {
  try {
    const r = await fetch('about')
    if (!r.ok) throw new Error()
    const d = await r.json()
    $('comfy').href = `http://${location.hostname}:${d.comfyPort}`
    if (d.name) { $('title').textContent = `Helper: ${d.name}`; document.title = `ComfyUI helper: ${d.name}` }
  } catch { setTimeout(about, 3000) }
}
about()
paint()
listen()
