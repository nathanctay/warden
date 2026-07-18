;(() => {
  const PAGE_LIMIT = 25

  const els = {
    skipLink: document.getElementById("skip-link"),
    main: document.getElementById("main"),
    announce: document.getElementById("announce"),
    sessionLine: document.getElementById("session-line"),
    logoutBtn: document.getElementById("logout-btn"),
    viewLogin: document.getElementById("view-login"),
    viewList: document.getElementById("view-list"),
    viewDetail: document.getElementById("view-detail"),
    loginTitle: document.getElementById("login-title"),
    loginForm: document.getElementById("login-form"),
    loginUsername: document.getElementById("login-username"),
    loginPassword: document.getElementById("login-password"),
    loginStatus: document.getElementById("login-status"),
    loginSubmit: document.getElementById("login-submit"),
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
  let session = null // { username, subject, roles } | null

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

  function wipeSensitiveUI() {
    cancelListRequests()
    resetDetail()
    listState.items = []
    listState.cursor = ""
    clearChildren(els.caseRows)
    els.listMore.hidden = true
    setStatus(els.listStatus, "", null)
    els.caseData.textContent = ""
    clearChildren(els.detailMeta)
    clearChildren(els.timeline)
    restoreCaseId = ""
  }

  function showLogin() {
    els.viewLogin.hidden = false
    els.viewList.hidden = true
    els.viewDetail.hidden = true
    els.logoutBtn.hidden = true
    els.sessionLine.textContent = "Not signed in"
  }

  function showList() {
    els.viewLogin.hidden = true
    els.viewList.hidden = false
    els.viewDetail.hidden = true
  }

  function showDetail() {
    els.viewLogin.hidden = true
    els.viewList.hidden = true
    els.viewDetail.hidden = false
  }

  function sessionFromBody(body) {
    return {
      username: body.username,
      subject: body.subject,
      roles: Array.isArray(body.roles) ? body.roles : [],
    }
  }

  function renderSession() {
    if (!session) {
      els.sessionLine.textContent = "Not signed in"
      els.logoutBtn.hidden = true
      return
    }
    const roles = session.roles.join(", ")
    els.sessionLine.textContent = session.username + " · " + session.subject + (roles ? " · " + roles : "")
    els.logoutBtn.hidden = false
  }

  async function apiJSON(url, options) {
    const opts = options || {}
    const res = await fetch(url, {
      method: opts.method || "GET",
      headers: Object.assign({ Accept: "application/json" }, opts.headers || {}),
      body: opts.body,
      credentials: "same-origin",
      signal: opts.signal,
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
    return { res, body }
  }

  async function requireSessionOrLogin() {
    const { res, body } = await apiJSON("/auth/me")
    if (res.status === 401) {
      session = null
      wipeSensitiveUI()
      showLogin()
      renderSession()
      focusEl(els.loginTitle)
      return false
    }
    if (!res.ok) {
      session = null
      wipeSensitiveUI()
      showLogin()
      setStatus(els.loginStatus, (body && body.error) || "Session check failed", "error")
      renderSession()
      return false
    }
    session = sessionFromBody(body)
    renderSession()
    return true
  }

  async function handleUnauthorized() {
    session = null
    wipeSensitiveUI()
    showLogin()
    renderSession()
    setStatus(els.loginStatus, "Session expired. Sign in again.", "error")
    announce("Session expired")
    focusEl(els.loginTitle)
  }

  async function apiGet(url, signal) {
    const { res, body } = await apiJSON(url, { signal })
    if (res.status === 401) {
      await handleUnauthorized()
      const err = new Error("unauthorized")
      err.status = 401
      throw err
    }
    if (!res.ok) {
      const msg = body && body.error ? body.error : "Request failed (" + res.status + ")"
      const err = new Error(msg)
      err.status = res.status
      throw err
    }
    return body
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
      tr.appendChild(idTd)
      tr.appendChild(text("td", c.workflow + " v" + c.workflow_version, "mono"))
      const stateTd = document.createElement("td")
      stateTd.appendChild(text("span", c.state, "state-pill"))
      tr.appendChild(stateTd)
      tr.appendChild(text("td", String(c.version), "mono"))
      tr.appendChild(text("td", formatTime(c.updated_at), "mono"))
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
        setStatus(els.listStatus, "No cases yet.", "empty")
        if (!els.viewList.hidden) announce("No cases found")
      } else {
        setStatus(els.listStatus, listState.items.length + " case(s) loaded", null)
        if (!els.viewList.hidden) announce(append ? "Loaded more cases" : "Cases loaded")
      }
    } catch (err) {
      if (err.name === "AbortError" || err.status === 401) return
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
      if (err.name === "AbortError" || err.status === 401) return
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
      if (err.name === "AbortError" || err.status === 401) return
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

  async function openList() {
    resetDetail()
    showList()
    if (listState.items.length === 0 && !listState.loading) {
      resetList()
      await loadCases(false)
    } else {
      updateListPager()
    }
    focusListRestore()
  }

  async function route() {
    if (!session) {
      showLogin()
      return
    }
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
    await openList()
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

  els.loginForm.addEventListener("submit", async (event) => {
    event.preventDefault()
    els.loginSubmit.disabled = true
    setStatus(els.loginStatus, "Signing in…", null)
    try {
      const { res, body } = await apiJSON("/auth/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          username: els.loginUsername.value,
          password: els.loginPassword.value,
        }),
      })
      if (!res.ok) {
        setStatus(els.loginStatus, (body && body.error) || "Sign in failed", "error")
        announce("Sign in failed")
        return
      }
      session = sessionFromBody(body)
      els.loginPassword.value = ""
      setStatus(els.loginStatus, "", null)
      renderSession()
      announce("Signed in")
      if (!location.hash || location.hash === "#" || location.hash === "#/") {
        history.replaceState(null, "", "#/")
      }
      await route()
    } catch {
      setStatus(els.loginStatus, "Sign in failed", "error")
    } finally {
      els.loginSubmit.disabled = false
    }
  })

  els.logoutBtn.addEventListener("click", async () => {
    try {
      const { res, body } = await apiJSON("/auth/logout", { method: "POST" })
      if (res.status !== 204) {
        setStatus(els.loginStatus, (body && body.error) || "Sign out failed", "error")
        announce("Sign out failed")
        return
      }
    } catch {
      setStatus(els.loginStatus, "Sign out failed", "error")
      announce("Sign out failed")
      return
    }
    session = null
    wipeSensitiveUI()
    showLogin()
    renderSession()
    setStatus(els.loginStatus, "", null)
    announce("Signed out")
    focusEl(els.loginTitle)
  })

  window.addEventListener("hashchange", () => {
    if (!session) {
      showLogin()
      return
    }
    route()
  })

  ;(async function boot() {
    if (!location.hash || location.hash === "#") {
      history.replaceState(null, "", "#/")
    }
    const ok = await requireSessionOrLogin()
    if (!ok) return
    await route()
  })()
})()
