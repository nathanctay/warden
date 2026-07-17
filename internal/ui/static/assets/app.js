;(() => {
  const PAGE_LIMIT = 25

  const els = {
    skipLink: document.getElementById("skip-link"),
    main: document.getElementById("main"),
    announce: document.getElementById("announce"),
    viewList: document.getElementById("view-list"),
    viewDetail: document.getElementById("view-detail"),
    listTitle: document.getElementById("list-title"),
    listStatus: document.getElementById("list-status"),
    caseRows: document.getElementById("case-rows"),
    listMore: document.getElementById("list-more"),
    detailStatus: document.getElementById("detail-status"),
    detailTitle: document.getElementById("detail-title"),
    detailMeta: document.getElementById("detail-meta"),
    caseData: document.getElementById("case-data"),
    timeline: document.getElementById("timeline"),
    historyMore: document.getElementById("history-more"),
  }

  const listState = {
    items: [],
    cursor: "",
    loading: false,
    controller: null,
    generation: 0,
  }

  const detailState = {
    caseId: "",
    caseObj: null,
    events: [],
    cursor: "",
    loadingCase: false,
    loadingHistory: false,
    controller: null,
    generation: 0,
  }

  let restoreCaseId = ""

  function announce(msg) {
    els.announce.textContent = msg
  }

  function setStatus(el, msg, kind) {
    el.textContent = msg
    el.classList.toggle("is-error", kind === "error")
    el.classList.toggle("is-empty", kind === "empty")
  }

  function clearChildren(node) {
    while (node.firstChild) {
      node.removeChild(node.firstChild)
    }
  }

  function text(tag, value, className) {
    const node = document.createElement(tag)
    if (className) node.className = className
    node.textContent = value
    return node
  }

  function focusEl(el) {
    if (!el) return
    try {
      el.focus({ preventScroll: true })
    } catch {
      el.focus()
    }
  }

  function formatTime(iso) {
    if (!iso) return "—"
    const d = new Date(iso)
    if (Number.isNaN(d.getTime())) return iso
    return d.toLocaleString(undefined, {
      year: "numeric",
      month: "short",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    })
  }

  function prettyJSON(raw) {
    if (raw == null) return "{}"
    try {
      return JSON.stringify(typeof raw === "string" ? JSON.parse(raw) : raw, null, 2)
    } catch {
      return String(raw)
    }
  }

  function parseRoute() {
    const raw = (location.hash || "#/").replace(/^#/, "")
    const path = raw.startsWith("/") ? raw : "/" + raw
    const parts = path.split("/").filter(Boolean)
    if (parts.length === 0) {
      return { view: "list", caseId: "" }
    }
    if (parts[0] === "cases" && parts[1]) {
      return { view: "detail", caseId: decodeURIComponent(parts[1]) }
    }
    return { view: "list", caseId: "" }
  }

  async function apiGet(url, signal) {
    const res = await fetch(url, {
      method: "GET",
      headers: { Accept: "application/json" },
      signal,
    })
    const textBody = await res.text()
    let body = null
    if (textBody) {
      try {
        body = JSON.parse(textBody)
      } catch {
        body = null
      }
    }
    if (!res.ok) {
      const msg = body && body.error ? body.error : "Request failed (" + res.status + ")"
      const err = new Error(msg)
      err.status = res.status
      throw err
    }
    return body
  }

  function abort(state) {
    if (state.controller) {
      state.controller.abort()
      state.controller = null
    }
  }

  function cancelListRequests() {
    abort(listState)
    listState.generation += 1
    listState.loading = false
    updateListPager()
  }

  function showList() {
    els.viewList.hidden = false
    els.viewDetail.hidden = true
  }

  function showDetail() {
    els.viewList.hidden = true
    els.viewDetail.hidden = false
  }

  function focusListRestore() {
    if (restoreCaseId) {
      const link = els.caseRows.querySelector('[data-case-id="' + CSS.escape(restoreCaseId) + '"]')
      if (link) {
        focusEl(link)
        return
      }
    }
    focusEl(els.listTitle)
  }

  function resetList() {
    cancelListRequests()
    listState.items = []
    listState.cursor = ""
    clearChildren(els.caseRows)
    els.listMore.hidden = true
    els.listMore.disabled = false
    setStatus(els.listStatus, "", null)
  }

  function resetDetail() {
    abort(detailState)
    detailState.generation += 1
    detailState.caseId = ""
    detailState.caseObj = null
    detailState.events = []
    detailState.cursor = ""
    detailState.loadingCase = false
    detailState.loadingHistory = false
    clearChildren(els.detailMeta)
    clearChildren(els.timeline)
    els.caseData.textContent = ""
    els.detailTitle.textContent = "Case"
    els.historyMore.hidden = true
    els.historyMore.disabled = false
    setStatus(els.detailStatus, "", null)
  }

  function renderCaseRows(items, append) {
    if (!append) clearChildren(els.caseRows)
    for (const c of items) {
      const tr = document.createElement("tr")

      const idTd = document.createElement("td")
      const link = document.createElement("a")
      link.href = "#/cases/" + encodeURIComponent(c.id)
      link.className = "case-id"
      link.dataset.caseId = c.id
      link.textContent = c.id
      idTd.appendChild(link)

      const wfTd = text("td", c.workflow + " v" + c.workflow_version, "mono")
      const stateTd = document.createElement("td")
      stateTd.appendChild(text("span", c.state, "state-pill"))
      const verTd = text("td", String(c.version), "mono")
      const updTd = text("td", formatTime(c.updated_at), "mono")

      tr.appendChild(idTd)
      tr.appendChild(wfTd)
      tr.appendChild(stateTd)
      tr.appendChild(verTd)
      tr.appendChild(updTd)
      els.caseRows.appendChild(tr)
    }
  }

  function updateListPager() {
    const hasMore = Boolean(listState.cursor)
    els.listMore.hidden = !hasMore
    els.listMore.disabled = listState.loading || !hasMore
  }

  async function loadCases(append) {
    if (listState.loading) return
    if (append && !listState.cursor) return

    listState.loading = true
    updateListPager()
    setStatus(els.listStatus, append ? "Loading older cases…" : "Loading cases…", null)

    abort(listState)
    const controller = new AbortController()
    listState.controller = controller
    const generation = listState.generation

    const params = new URLSearchParams({ limit: String(PAGE_LIMIT) })
    if (append && listState.cursor) {
      params.set("cursor", listState.cursor)
    }

    try {
      const page = await apiGet("/cases?" + params.toString(), controller.signal)
      if (controller.signal.aborted || generation !== listState.generation) return

      const items = Array.isArray(page.items) ? page.items : []
      if (append) {
        listState.items = listState.items.concat(items)
      } else {
        listState.items = items
      }
      listState.cursor = page.next_cursor || ""
      renderCaseRows(items, append)

      if (listState.items.length === 0) {
        setStatus(els.listStatus, "No cases yet. Create one via the API, then refresh.", "empty")
        if (!els.viewList.hidden) announce("No cases found")
      } else {
        setStatus(els.listStatus, listState.items.length + " case(s) loaded", null)
        if (!els.viewList.hidden) announce(append ? "Loaded more cases" : "Cases loaded")
      }
    } catch (err) {
      if (err.name === "AbortError") return
      if (generation !== listState.generation) return
      setStatus(els.listStatus, err.message || "Failed to load cases", "error")
      if (!els.viewList.hidden) announce("Error loading cases")
    } finally {
      if (generation === listState.generation) {
        listState.loading = false
        if (listState.controller === controller) {
          listState.controller = null
        }
        updateListPager()
      }
    }
  }

  function renderDetailMeta(c) {
    clearChildren(els.detailMeta)
    const fields = [
      ["ID", c.id],
      ["Workflow", c.workflow + " v" + c.workflow_version],
      ["State", c.state],
      ["Case version", String(c.version)],
      ["Updated", formatTime(c.updated_at)],
    ]
    for (const [label, value] of fields) {
      const item = document.createElement("div")
      item.className = "meta-item"
      item.appendChild(text("dt", label))
      item.appendChild(text("dd", value))
      els.detailMeta.appendChild(item)
    }
  }

  function renderEvents(events, append) {
    if (!append) clearChildren(els.timeline)
    for (const e of events) {
      const li = document.createElement("li")
      li.className = "timeline-item"

      const head = document.createElement("div")
      head.className = "event-head"

      const from = e.from_state || "∅"
      head.appendChild(text("span", from + " → " + e.to_state, "event-states"))
      head.appendChild(text("span", e.actor || "—", "event-actor"))
      head.appendChild(text("time", formatTime(e.created_at), "event-time"))

      li.appendChild(head)

      if (e.reason) {
        li.appendChild(text("p", e.reason, "event-reason"))
      }

      const details = document.createElement("details")
      details.className = "event-data"
      details.appendChild(text("summary", "Event data"))
      details.appendChild(text("pre", prettyJSON(e.data), "json-block"))
      li.appendChild(details)

      els.timeline.appendChild(li)
    }
  }

  function updateHistoryPager() {
    const busy = detailState.loadingCase || detailState.loadingHistory
    const hasMore = Boolean(detailState.cursor)
    els.historyMore.hidden = !hasMore
    els.historyMore.disabled = busy || !hasMore
  }

  async function loadHistory(append, generation, signal) {
    if (!detailState.caseId) return
    if (detailState.loadingHistory) return
    if (append && !detailState.cursor) return

    detailState.loadingHistory = true
    updateHistoryPager()
    if (append) {
      setStatus(els.detailStatus, "Loading later events…", null)
    }

    const params = new URLSearchParams({ limit: String(PAGE_LIMIT) })
    if (append && detailState.cursor) {
      params.set("cursor", detailState.cursor)
    }

    try {
      const page = await apiGet(
        "/cases/" + encodeURIComponent(detailState.caseId) + "/history?" + params.toString(),
        signal
      )
      if (generation !== detailState.generation || signal.aborted) return

      const items = Array.isArray(page.items) ? page.items : []
      if (append) {
        detailState.events = detailState.events.concat(items)
      } else {
        detailState.events = items
      }
      detailState.cursor = page.next_cursor || ""
      renderEvents(items, append)

      if (detailState.events.length === 0) {
        setStatus(els.detailStatus, "Case loaded. No history events.", null)
      } else {
        setStatus(els.detailStatus, "", null)
        if (!els.viewDetail.hidden) {
          announce(append ? "Loaded more history" : "Case " + detailState.caseId + " loaded")
        }
      }
    } catch (err) {
      if (err.name === "AbortError") return
      if (generation !== detailState.generation) return
      setStatus(els.detailStatus, err.message || "Failed to load history", "error")
      if (!els.viewDetail.hidden) announce("Error loading history")
    } finally {
      if (generation === detailState.generation) {
        detailState.loadingHistory = false
        updateHistoryPager()
      }
    }
  }

  async function loadDetail(caseId) {
    cancelListRequests()
    resetDetail()
    const generation = detailState.generation
    detailState.caseId = caseId
    restoreCaseId = caseId
    showDetail()
    els.detailTitle.textContent = caseId
    focusEl(els.detailTitle)

    detailState.loadingCase = true
    updateHistoryPager()
    setStatus(els.detailStatus, "Loading case…", null)

    const controller = new AbortController()
    detailState.controller = controller

    try {
      const c = await apiGet("/cases/" + encodeURIComponent(caseId), controller.signal)
      if (generation !== detailState.generation || controller.signal.aborted) return

      detailState.caseObj = c
      detailState.loadingCase = false
      els.detailTitle.textContent = c.id
      renderDetailMeta(c)
      els.caseData.textContent = prettyJSON(c.data)
      await loadHistory(false, generation, controller.signal)
    } catch (err) {
      if (err.name === "AbortError") return
      if (generation !== detailState.generation) return
      setStatus(els.detailStatus, err.message || "Failed to load case", "error")
      if (!els.viewDetail.hidden) announce("Error loading case")
      detailState.loadingCase = false
      updateHistoryPager()
    } finally {
      if (generation === detailState.generation && detailState.controller === controller) {
        detailState.loadingCase = false
        if (!detailState.loadingHistory) {
          detailState.controller = null
        }
        updateHistoryPager()
      }
    }
  }

  async function loadMoreHistory() {
    if (!detailState.caseId || detailState.loadingHistory || detailState.loadingCase) return
    if (!detailState.cursor) return

    abort(detailState)
    const controller = new AbortController()
    detailState.controller = controller
    const generation = detailState.generation
    await loadHistory(true, generation, controller.signal)
    if (detailState.controller === controller) {
      detailState.controller = null
    }
  }

  async function openList(options) {
    const moveFocus = !options || options.focus !== false
    resetDetail()
    showList()
    if (listState.items.length === 0 && !listState.loading) {
      resetList()
      await loadCases(false)
    } else {
      updateListPager()
    }
    if (moveFocus) focusListRestore()
  }

  async function route() {
    const { view, caseId } = parseRoute()
    if (view === "detail") {
      if (detailState.caseId !== caseId || !detailState.caseObj) {
        await loadDetail(caseId)
      } else {
        showDetail()
        focusEl(els.detailTitle)
      }
      return
    }
    await openList({ focus: true })
  }

  els.skipLink.addEventListener("click", (event) => {
    event.preventDefault()
    focusEl(els.main)
  })

  els.listMore.addEventListener("click", () => {
    loadCases(true)
  })

  els.historyMore.addEventListener("click", () => {
    loadMoreHistory()
  })

  window.addEventListener("hashchange", () => {
    route()
  })

  if (!location.hash || location.hash === "#") {
    history.replaceState(null, "", "#/")
  }

  // Initial route: focus the active view heading after first paint.
  route().then(() => {
    const { view } = parseRoute()
    if (view === "detail") {
      focusEl(els.detailTitle)
    } else {
      focusEl(els.listTitle)
    }
  })
})()
