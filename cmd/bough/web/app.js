(() => {
  const $ = (id) => document.getElementById(id);
  const enc = new TextEncoder();

  const state = {
    info: null,
    lastDiff: null,
    history: [],
    snapshots: [],
    limits: { pageSize: 4096, maxKeyBytes: 1024, maxValueBytes: 2048, maxEntryBytes: 2039, freeIdsPerPage: 510 },
    overlay: "normal",
    tracePages: new Set(),
    trace: null,
    treeZoom: 1,
    drawerPageId: null,
    drawerFullHex: false,
    comparingSnapId: null,
    benchRounds: [],
  };

  function esc(s) {
    return String(s ?? "").replace(/[&<>"']/g, (c) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
    }[c]));
  }

  function fmtBytes(n) {
    if (n == null) return "—";
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  }

  function roleLabel(role) {
    const map = {
      meta_active: "META★",
      meta_prev: "META",
      meta_corrupt: "BAD!",
      internal: "INTL",
      leaf: "LEAF",
      free_chain: "F-CHN",
      pending_chain: "P-CHN",
      reusable: "FREE",
      pending: "PEND",
      unreferenced: "UNREF",
    };
    return map[role] || role;
  }

  function toast(msg, kind = "ok") {
    const el = document.createElement("div");
    el.className = `toast ${kind}`;
    el.textContent = msg;
    $("toastWrap").appendChild(el);
    setTimeout(() => el.remove(), 3400);
  }

  async function api(url, opts = {}) {
    const res = await fetch(url, {
      headers: opts.body ? { "Content-Type": "application/json" } : undefined,
      ...opts,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  // Tabs
  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".tab-panel").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      $(`tab-${btn.dataset.tab}`).classList.add("active");
      if (btn.dataset.tab === "tree") {
        loadKeys();
        renderTree();
      } else if (btn.dataset.tab === "mvcc") {
        renderSnapshots();
      } else if (btn.dataset.tab === "log") {
        renderLog();
      }
    });
  });

  // Load full state
  async function refreshState() {
    const data = await api("/api/state");
    state.info = data.info;
    state.lastDiff = data.lastDiff;
    state.history = data.history || [];
    state.snapshots = data.snapshots || [];
    if (data.limits) state.limits = data.limits;
    renderAll();
  }

  function renderAll() {
    if (!state.info) return;
    state.info.reusableIds = state.info.reusableIds || [];
    state.info.pendingIds = state.info.pendingIds || [];
    state.info.freeChainPages = state.info.freeChainPages || [];
    state.info.pendingChainPages = state.info.pendingChainPages || [];
    state.info.pageMap = state.info.pageMap || [];
    renderTopBar();
    renderDiffStrip();
    renderKPIs();
    renderMetaCards();
    renderPipelineAndFreeList();
    renderPageMap();
    renderTree();
    renderSnapshots();
    renderLog();
  }

  function renderTopBar() {
    const info = state.info;
    $("dbPath").textContent = info.path;
    const slotLetter = info.activeSlot === 0 ? "A" : info.activeSlot === 1 ? "B" : "?";
    $("pillMetaText").textContent = `Slot ${slotLetter} (p${info.activeSlot}) · seq #${info.seq} · root #${info.root}`;

    const vd = $("pillVerifyDot");
    vd.className = `dot ${info.verifyOk ? "dot-ok" : "dot-bad"}`;
    $("pillVerifyText").textContent = info.verifyOk ? `Sound (${info.keyCount} keys)` : "Corrupt!";

    const pr = $("pillReaders");
    if (info.activeReaders > 0) {
      pr.hidden = false;
      $("pillReadersText").textContent = `${info.activeReaders} live snapshot${info.activeReaders > 1 ? "s" : ""} · reuse paused`;
    } else {
      pr.hidden = true;
    }
  }

  function renderDiffStrip() {
    const d = state.lastDiff;
    const body = $("diffBody");
    if (!d) return;
    const slotName = (s) => (s === 0 ? "A" : s === 1 ? "B" : "?");
    const deltaB = d.fileSizeAfter - d.fileSizeBefore;
    const deltaStr = deltaB === 0 ? "Δfile 0 B (bounded!)" : `Δfile ${deltaB > 0 ? "+" : ""}${fmtBytes(deltaB)}`;
    const tags = [
      `<span class="diff-tag op">${esc(d.op)} ${esc(d.key || "")}</span>`,
      `<span class="diff-tag">seq ${d.seqBefore} → ${d.seqAfter}</span>`,
      `<span class="diff-tag">meta ${slotName(d.slotBefore)} → ${slotName(d.slotAfter)}</span>`,
      `<span class="diff-tag">root #${d.rootBefore} → #${d.rootAfter}</span>`,
      `<span class="diff-tag ${d.reusedPages.length ? "good" : ""}">reused ${d.reusedPages.length}</span>`,
      `<span class="diff-tag ${d.appendedPages.length ? "warn" : ""}">appended ${d.appendedPages.length}</span>`,
      `<span class="diff-tag pend">new pending ${d.newPending.length}</span>`,
      `<span class="diff-tag">${deltaStr}</span>`,
      `<span class="diff-tag muted">${(d.durationMicros / 1000).toFixed(2)} ms</span>`,
    ];
    if (d.reuseBlocked) {
      tags.push(`<span class="diff-tag warn">⚠ ${d.readersAtCommit} reader(s) paused reuse</span>`);
    }
    body.innerHTML = tags.join("");
  }

  function renderKPIs() {
    const info = state.info;
    $("kpiFileSize").textContent = fmtBytes(info.fileSize);
    $("kpiPages").textContent = `${info.pages} pages × ${info.pageSize} B`;
    $("kpiKeys").textContent = info.keyCount;
    $("kpiTreeShape").textContent = `height ${info.treeHeight} · ${info.internalCount} intl · ${info.leafCount} leaf`;
    $("kpiReusable").textContent = info.reusableIds.length;
    $("kpiPending").textContent = info.pendingIds.length;
    $("kpiChain").textContent = info.freeChainPages.length + info.pendingChainPages.length;
  }

  function renderMetaCard(el, m) {
    const cls = m.active ? "is-active" : m.fallback ? "is-fallback" : "is-corrupt";
    const badge = m.active
      ? `<span class="badge badge-active">ACTIVE</span>`
      : m.fallback
      ? `<span class="badge badge-fallback">FALLBACK</span>`
      : `<span class="badge badge-corrupt">${m.seq === 0 && !m.magicOk ? "UNUSED" : "INVALID"}</span>`;
    el.className = `card meta-card ${cls}`;
    el.innerHTML = `
      <div class="meta-head">
        <div class="meta-title">${esc(m.label)} ${badge}</div>
        <button class="btn btn-sm" data-open-page="${m.slot}">Inspect Page ${m.slot}</button>
      </div>
      <div class="meta-fields">
        <div class="meta-field"><div class="k">Magic</div><div class="v">${esc(m.rawMagic || "—")}</div></div>
        <div class="meta-field"><div class="k">Commit Seq</div><div class="v">${m.seq}</div></div>
        <div class="meta-field"><div class="k">Root Page</div><div class="v ${m.root ? "clickable" : ""}" ${m.root ? `data-open-page="${m.root}"` : ""}>${m.root === 0 ? "0 (empty)" : `#${m.root}`}</div></div>
        <div class="meta-field"><div class="k">npages</div><div class="v">${m.npages}</div></div>
        <div class="meta-field"><div class="k">freeHead</div><div class="v ${m.freeHead ? "clickable" : ""}" ${m.freeHead ? `data-open-page="${m.freeHead}"` : ""}>${m.freeHead === 0 ? "0 (none)" : `#${m.freeHead}`}</div></div>
        <div class="meta-field"><div class="k">pendingHead</div><div class="v ${m.pendingHead ? "clickable" : ""}" ${m.pendingHead ? `data-open-page="${m.pendingHead}"` : ""}>${m.pendingHead === 0 ? "0 (none)" : `#${m.pendingHead}`}</div></div>
      </div>
      <div class="meta-crc">
        <span>CRC-32 stored: <strong>${esc(m.storedCrc || "—")}</strong> · computed: <strong>${esc(m.computedCrc || "—")}</strong></span>
        <span class="${m.valid ? "accent-green" : "accent-red"}">${m.valid ? "✓ checksum valid" : esc(m.reason || "invalid")}</span>
      </div>
    `;
    el.querySelectorAll("[data-open-page]").forEach((node) => {
      node.addEventListener("click", () => openPageDrawer(Number(node.dataset.openPage)));
    });
  }

  function renderMetaCards() {
    renderMetaCard($("metaCardA"), state.info.metaA);
    renderMetaCard($("metaCardB"), state.info.metaB);
  }

  function renderChips(el, ids, cls) {
    if (!ids || ids.length === 0) {
      el.innerHTML = `<span class="muted" style="font-size:11px">empty</span>`;
      return;
    }
    const maxShow = 60;
    const html = ids.slice(0, maxShow).map((id) =>
      `<button class="pg-chip ${cls}" data-open-page="${id}">#${id}</button>`
    );
    if (ids.length > maxShow) {
      html.push(`<span class="muted" style="font-size:11px">+${ids.length - maxShow} more</span>`);
    }
    el.innerHTML = html.join("");
    el.querySelectorAll("[data-open-page]").forEach((b) =>
      b.addEventListener("click", () => openPageDrawer(Number(b.dataset.openPage)))
    );
  }

  function renderPipelineAndFreeList() {
    const info = state.info;
    const d = state.lastDiff;
    const boxes = ["pipeWrite", "pipeSync1", "pipeMeta", "pipeSync2"];
    boxes.forEach((id) => $(id).classList.toggle("lit", Boolean(d)));
    if (d) {
      $("pipeWriteDetail").textContent = `${d.newTreePages.length} tree + ${d.freeChainNow.length + d.pendingChainNow.length} chain pages`;
      $("pipeMetaDetail").textContent = `wrote slot ${d.slotAfter} (seq #${d.seqAfter})`;
      $("pipeSync2Detail").textContent = `durable in ${(d.durationMicros / 1000).toFixed(2)} ms`;
    }
    $("flPendingCount").textContent = `(${info.pendingIds.length})`;
    $("flReusableCount").textContent = `(${info.reusableIds.length})`;
    const chainAll = [...info.freeChainPages, ...info.pendingChainPages];
    $("flChainCount").textContent = `(${chainAll.length})`;
    renderChips($("flPendingChips"), info.pendingIds, "pending");
    renderChips($("flReusableChips"), info.reusableIds, "reusable");
    renderChips($("flChainChips"), chainAll, "chain");
  }

  function renderPageMap() {
    const info = state.info;
    const pm = $("pageMap");
    const changed = new Set(state.lastDiff ? state.lastDiff.changedPages : []);
    const mode = state.overlay;
    const maxTiles = 260;
    const list = info.pageMap.slice(0, maxTiles);

    pm.innerHTML = list.map((p) => {
      const pct = p.capacity ? Math.min(100, Math.round((p.usedBytes / p.capacity) * 100)) : 0;
      const classes = ["pm-tile"];
      if (mode === "active" && !p.inActiveTree && p.id >= 2) classes.push("dimmed");
      if (mode === "fallback" && !p.inFallbackTree && p.role !== "meta_prev") classes.push("dimmed");
      if (mode === "diff" && !changed.has(p.id)) classes.push("dimmed");
      if (mode === "diff" && changed.has(p.id)) classes.push("hi-diff");
      if (mode === "fallback" && p.inFallbackTree) classes.push("hi-fallback");
      if (state.tracePages.has(p.id)) classes.push("hi-trace");

      const title = [
        `Page #${p.id} — ${p.role}`,
        p.nkeys ? `${p.nkeys} keys/ids` : "",
        `used ${p.usedBytes} / ${p.capacity} B (${pct}%)`,
        p.firstKey ? `first: ${p.firstKey}` : "",
        p.inActiveTree ? "In ACTIVE tree" : "",
        p.inFallbackTree ? "In FALLBACK tree (quarantine reason)" : "",
      ].filter(Boolean).join("\n");

      return `
        <button class="${classes.join(" ")}" data-open-page="${p.id}" title="${esc(title)}">
          <div class="pm-bar role-${p.role}"></div>
          <div class="pm-id">#${p.id}</div>
          <div class="pm-tag">${roleLabel(p.role)}${p.nkeys ? `·${p.nkeys}` : ""}</div>
          <div class="pm-fill" style="width:${pct}%"></div>
        </button>`;
    }).join("");

    pm.querySelectorAll("[data-open-page]").forEach((b) =>
      b.addEventListener("click", () => openPageDrawer(Number(b.dataset.openPage)))
    );
    $("pageMapNote").textContent = info.pageMap.length > maxTiles
      ? `Showing first ${maxTiles} of ${info.pageMap.length} pages. Use Page Inspector prev/next buttons to inspect any page.`
      : `Showing all ${info.pageMap.length} pages (${fmtBytes(info.fileSize)} total).`;
  }

  document.querySelectorAll("#overlayModes .seg").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll("#overlayModes .seg").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
      state.overlay = btn.dataset.overlay;
      renderPageMap();
    });
  });

  // Page Inspector Drawer
  async function openPageDrawer(id, fullHex = state.drawerFullHex) {
    state.drawerPageId = id;
    state.drawerFullHex = fullHex;
    $("drawerBackdrop").hidden = false;
    $("pageDrawer").classList.add("open");
    $("drawerTitle").textContent = `Page #${id}`;
    $("drawerBody").innerHTML = `<div class="muted">Loading page #${id}…</div>`;
    try {
      const pd = await api(`/api/page?id=${id}&full=${fullHex ? 1 : 0}`);
      renderDrawer(pd);
    } catch (e) {
      $("drawerBody").innerHTML = `<div class="accent-red">${esc(e.message)}</div>`;
    }
  }

  function closeDrawer() {
    $("drawerBackdrop").hidden = true;
    $("pageDrawer").classList.remove("open");
    state.drawerPageId = null;
  }

  $("btnCloseDrawer").addEventListener("click", closeDrawer);
  $("drawerBackdrop").addEventListener("click", closeDrawer);
  $("btnPrevPage").addEventListener("click", () => {
    if (state.drawerPageId != null && state.drawerPageId > 0) openPageDrawer(state.drawerPageId - 1);
  });
  $("btnNextPage").addEventListener("click", () => {
    if (state.drawerPageId != null && state.info && state.drawerPageId + 1 < state.info.pages) openPageDrawer(state.drawerPageId + 1);
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && state.drawerPageId != null) closeDrawer();
  });

  function renderDrawer(pd) {
    const pct = Math.min(100, Math.round((pd.usedBytes / pd.capacity) * 100));
    const badges = [`<span class="badge badge-${pd.typeName === "freelist" ? "chain" : pd.typeName === "internal" ? "internal" : pd.typeName === "leaf" ? "leaf" : pd.role === "meta_active" ? "active" : pd.role === "meta_prev" ? "fallback" : "pending"}">${esc(pd.role)}</span>`];
    if (pd.inActiveTree) badges.push(`<span class="badge badge-active">Active Tree</span>`);
    if (pd.inFallbackTree) badges.push(`<span class="badge badge-fallback">Fallback Tree</span>`);
    $("drawerTitle").textContent = `Page #${pd.id} · ${pd.typeName.toUpperCase()} (${pd.typeByte})`;
    $("drawerBadges").innerHTML = badges.join("");

    let content = `
      <div>
        <div class="field-label">
          <span>Page Occupancy</span>
          <span class="mono">${pd.usedBytes} / ${pd.capacity} bytes (${pct}%)</span>
        </div>
        <div class="occ-bar"><div class="occ-fill" style="width:${pct}%"></div></div>
      </div>
    `;

    if (pd.meta) {
      const m = pd.meta;
      content += `
        <div class="meta-fields">
          <div class="meta-field"><div class="k">Magic</div><div class="v">${esc(m.rawMagic)}</div></div>
          <div class="meta-field"><div class="k">Seq</div><div class="v">${m.seq}</div></div>
          <div class="meta-field"><div class="k">Root</div><div class="v">${m.root}</div></div>
          <div class="meta-field"><div class="k">npages</div><div class="v">${m.npages}</div></div>
          <div class="meta-field"><div class="k">freeHead</div><div class="v">${m.freeHead}</div></div>
          <div class="meta-field"><div class="k">pendingHead</div><div class="v">${m.pendingHead}</div></div>
        </div>
        <div class="meta-crc">
          <span>CRC-32: ${esc(m.storedCrc)} (expected ${esc(m.computedCrc)})</span>
          <span class="${m.valid ? "accent-green" : "accent-red"}">${m.valid ? "✓ Valid" : esc(m.reason)}</span>
        </div>
      `;
    } else if (pd.leafEntries && pd.leafEntries.length) {
      content += `
        <div>
          <div class="field-label" style="margin-bottom:5px"><span>Leaf Cells (${pd.leafEntries.length})</span><span>header: 3 B · cell: kl(2)+vl(4)+k+v</span></div>
          <div class="table-wrap" style="max-height:240px">
            <table class="data-table">
              <thead><tr><th>#</th><th>Key</th><th>Value</th><th class="num">B</th></tr></thead>
              <tbody>
                ${pd.leafEntries.map((e) => `
                  <tr>
                    <td class="mono muted">${e.index}</td>
                    <td class="mono">${esc(e.key)}</td>
                    <td class="mono val-cell" title="${esc(e.val)}">${esc(e.val)}</td>
                    <td class="mono num muted">${6 + e.keyLen + e.valLen}</td>
                  </tr>`).join("")}
              </tbody>
            </table>
          </div>
        </div>`;
    } else if (pd.intlEntries && pd.intlEntries.length) {
      content += `
        <div>
          <div class="field-label" style="margin-bottom:5px"><span>Internal Separators (${pd.intlEntries.length})</span><span>click child page to jump</span></div>
          <div class="table-wrap" style="max-height:240px">
            <table class="data-table">
              <thead><tr><th>#</th><th>Child Page</th><th>Smallest Key</th></tr></thead>
              <tbody>
                ${pd.intlEntries.map((e) => `
                  <tr>
                    <td class="mono muted">${e.index}</td>
                    <td><button class="pg-chip" data-jump="${e.pageId}">#${e.pageId}</button></td>
                    <td class="mono">${esc(e.sepKey)}</td>
                  </tr>`).join("")}
              </tbody>
            </table>
          </div>
        </div>`;
    } else if (pd.typeName === "freelist") {
      content += `
        <div>
          <div class="field-label" style="margin-bottom:5px">
            <span>Free-List IDs (${pd.nkeys} / ${state.limits.freeIdsPerPage})</span>
            <span>next chain page: ${pd.freeNext ? `<button class="pg-chip chain" data-jump="${pd.freeNext}">#${pd.freeNext}</button>` : "0 (end)"}</span>
          </div>
          <div class="chip-list" style="max-height:160px">
            ${(pd.freeIds || []).map((fid) => `<button class="pg-chip" data-jump="${fid}">#${fid}</button>`).join("") || `<span class="muted">empty</span>`}
          </div>
        </div>`;
    }

    content += `
      <div>
        <div class="field-label" style="margin-bottom:5px">
          <span>Hex Dump (${pd.hexTruncated ? "used slice" : "full 4096 B"})</span>
          <button class="btn-link" id="btnToggleHex">${pd.hexTruncated ? "Show full 4 KB" : "Show compact"}</button>
        </div>
        <pre class="hex-dump">${esc(pd.hexDump)}</pre>
      </div>
    `;
    $("drawerBody").innerHTML = content;
    $("drawerBody").querySelectorAll("[data-jump]").forEach((b) =>
      b.addEventListener("click", () => openPageDrawer(Number(b.dataset.jump)))
    );
    $("btnToggleHex").addEventListener("click", () => openPageDrawer(pd.id, pd.hexTruncated));
  }

  // KV Console
  function updateByteMeters() {
    const kl = enc.encode($("inputKey").value).length;
    const vl = enc.encode($("inputVal").value).length;
    const el = kl + vl;
    $("keyByteCount").textContent = `${kl} / ${state.limits.maxKeyBytes} B`;
    $("valByteCount").textContent = `${vl} / ${state.limits.maxValueBytes} B`;
    $("entryByteCount").textContent = `entry: ${el} / ${state.limits.maxEntryBytes} B`;
    const pct = Math.min(100, (el / state.limits.maxEntryBytes) * 100);
    const fill = $("entryMeterFill");
    fill.style.width = `${pct}%`;
    fill.classList.toggle("over", el > state.limits.maxEntryBytes || kl > state.limits.maxKeyBytes || vl > state.limits.maxValueBytes);
  }
  $("inputKey").addEventListener("input", updateByteMeters);
  $("inputVal").addEventListener("input", updateByteMeters);

  async function loadKeys() {
    const prefix = $("keysFilter").value.trim();
    const data = await api(`/api/keys?prefix=${encodeURIComponent(prefix)}&limit=300`);
    $("keysSummary").textContent = `${data.total} key${data.total === 1 ? "" : "s"} in root #${data.root}` + (data.total > data.pairs.length ? ` (showing first ${data.pairs.length})` : "");
    const tbody = $("keysTbody");
    if (!data.pairs.length) {
      tbody.innerHTML = `<tr><td colspan="4" class="muted">No matching keys.</td></tr>`;
      return;
    }
    tbody.innerHTML = data.pairs.map((p) => `
      <tr>
        <td class="mono"><button class="btn-link" data-trace-key="${esc(p.key)}">${esc(p.key)}</button></td>
        <td class="mono val-cell" title="${esc(p.value)}">${esc(p.value)}</td>
        <td class="mono num muted">${p.keyLen + p.valLen}</td>
        <td class="num"><button class="btn-link accent-red" data-del-key="${esc(p.key)}">del</button></td>
      </tr>`).join("");
    tbody.querySelectorAll("[data-trace-key]").forEach((b) =>
      b.addEventListener("click", () => {
        $("inputKey").value = b.dataset.traceKey;
        updateByteMeters();
        runTrace(b.dataset.traceKey);
      })
    );
    tbody.querySelectorAll("[data-del-key]").forEach((b) =>
      b.addEventListener("click", () => deleteKey(b.dataset.delKey))
    );
  }

  let filterTimer;
  $("keysFilter").addEventListener("input", () => {
    clearTimeout(filterTimer);
    filterTimer = setTimeout(loadKeys, 160);
  });

  $("kvForm").addEventListener("submit", async (e) => {
    e.preventDefault();
    const key = $("inputKey").value;
    const value = $("inputVal").value;
    try {
      const res = await api("/api/set", { method: "POST", body: JSON.stringify({ key, value }) });
      state.info = res.info;
      state.lastDiff = res.diff;
      state.history.unshift(res.diff);
      renderAll();
      loadKeys();
      toast(`Set "${key}" — seq #${res.diff.seqAfter} (slot ${res.diff.slotAfter === 0 ? "A" : "B"})`);
    } catch (err) {
      toast(err.message, "err");
    }
  });

  async function runTrace(key) {
    if (!key) return;
    try {
      const tr = await api(`/api/key?k=${encodeURIComponent(key)}`);
      state.trace = tr;
      state.tracePages = new Set(tr.steps.map((s) => s.pageId));
      if (tr.found) $("inputVal").value = tr.value;
      updateByteMeters();
      $("traceBox").hidden = false;
      $("traceContent").innerHTML = `
        <div style="margin-bottom:5px">${tr.found ? `<span class="accent-green">✓ FOUND</span> value: <code>${esc(tr.value)}</code>` : `<span class="accent-amber">✗ NOT FOUND</span>`} · ${tr.steps.length} page read(s)</div>
        ${tr.steps.map((s) => `
          <div class="trace-step">
            <span class="muted">d${s.depth}</span>
            <button class="pg-chip" data-open-page="${s.pageId}">#${s.pageId}</button>
            <span class="badge badge-${s.type}">${s.type}</span>
            <span>${s.type === "internal" ? `slot[${s.chosenIdx}] "${esc(s.chosenKey)}" → #${s.nextPageId}` : s.found ? `match[${s.chosenIdx}] "${esc(s.chosenKey)}"` : `insert pos ${s.chosenIdx}`}</span>
          </div>`).join("")}
      `;
      $("traceContent").querySelectorAll("[data-open-page]").forEach((b) =>
        b.addEventListener("click", () => openPageDrawer(Number(b.dataset.openPage)))
      );
      renderPageMap();
      renderTree();
    } catch (err) {
      toast(err.message, "err");
    }
  }

  $("btnGet").addEventListener("click", () => runTrace($("inputKey").value));
  $("btnClearTrace").addEventListener("click", () => {
    state.trace = null;
    state.tracePages = new Set();
    $("traceBox").hidden = true;
    renderPageMap();
    renderTree();
  });

  async function deleteKey(key) {
    if (!key) return;
    try {
      const res = await api("/api/del", { method: "POST", body: JSON.stringify({ key }) });
      state.info = res.info;
      if (res.diff) {
        state.lastDiff = res.diff;
        state.history.unshift(res.diff);
      }
      renderAll();
      loadKeys();
      toast(res.deleted ? `Deleted "${key}"` : `Key "${key}" not found`, res.deleted ? "ok" : "err");
    } catch (err) {
      toast(err.message, "err");
    }
  }
  $("btnDel").addEventListener("click", () => deleteKey($("inputKey").value));

  async function runSeed(count, prefix, overwrite = false) {
    try {
      const res = await api("/api/seed", {
        method: "POST",
        body: JSON.stringify({ count, prefix, valueSize: 64, overwrite }),
      });
      state.info = res.info;
      state.lastDiff = res.diff;
      state.history.unshift(res.diff);
      renderAll();
      loadKeys();
      toast(`${overwrite ? "Rewrote" : "Seeded"} ${res.seeded} keys — ${state.info.pages} pages, ${state.info.reusableIds.length} reusable`);
    } catch (err) {
      toast(err.message, "err");
    }
  }

  $("btnQuickSeed").addEventListener("click", () => runSeed(60, "item:", false));
  $("btnSeedCustom").addEventListener("click", () => runSeed(Number($("seedCount").value) || 50, $("seedPrefix").value || "user:", false));
  $("btnOverwriteCustom").addEventListener("click", () => runSeed(Number($("seedCount").value) || 50, $("seedPrefix").value || "user:", true));

  $("btnResetDb").addEventListener("click", async () => {
    if (!confirm("Delete the current database file and start empty?")) return;
    try {
      const res = await api("/api/reset", { method: "POST", body: JSON.stringify({ confirm: state.info.path }) });
      state.info = res.info;
      state.lastDiff = null;
      state.history = [];
      state.snapshots = [];
      state.tracePages = new Set();
      $("traceBox").hidden = true;
      renderAll();
      loadKeys();
      toast("Database reset to empty (meta seq #1, root 0)");
    } catch (err) {
      toast(err.message, "err");
    }
  });

  $("btnVerifyTop").addEventListener("click", async () => {
    const res = await api("/api/verify");
    if (res.ok) {
      toast(`Verify OK: ${res.keys} keys, ${res.stats.Pages} pages (${(res.durationMicros / 1000).toFixed(2)} ms)`);
    } else {
      toast(`Verify FAILED: ${res.error}`, "err");
    }
    refreshState();
  });

  // B+Tree SVG Visualizer
  function renderTree() {
    const svg = $("treeSvg");
    const empty = $("treeEmpty");
    const root = state.info?.tree;
    if (!root) {
      svg.style.display = "none";
      empty.style.display = "block";
      return;
    }
    svg.style.display = "block";
    empty.style.display = "none";

    const nodeW = 166;
    const nodeH = 66;
    const gapX = 18;
    const gapY = 58;
    const pad = 20;

    // Assign subtree widths & x/y coordinates
    function measure(n) {
      if (!n.children || n.children.length === 0) {
        n._w = nodeW;
        return nodeW;
      }
      let total = 0;
      n.children.forEach((c, i) => {
        if (i > 0) total += gapX;
        total += measure(c);
      });
      n._w = Math.max(nodeW, total);
      return n._w;
    }
    let maxDepth = 0;
    function layout(n, x, depth) {
      if (depth > maxDepth) maxDepth = depth;
      n._y = pad + depth * (nodeH + gapY);
      n._x = x + n._w / 2 - nodeW / 2;
      if (n.children && n.children.length) {
        let curX = x;
        const sumW = n.children.reduce((acc, c, i) => acc + c._w + (i > 0 ? gapX : 0), 0);
        if (sumW < n._w) curX += (n._w - sumW) / 2;
        n.children.forEach((c) => {
          layout(c, curX, depth + 1);
          curX += c._w + gapX;
        });
      }
    }
    const totalW = measure(root) + pad * 2;
    layout(root, pad, 0);
    const totalH = pad * 2 + (maxDepth + 1) * nodeH + maxDepth * gapY;

    const changedSet = new Set(state.lastDiff ? state.lastDiff.newTreePages : []);
    const edges = [];
    const nodes = [];

    function emit(n) {
      const cx = n._x + nodeW / 2;
      const by = n._y + nodeH;
      if (n.children) {
        n.children.forEach((c, i) => {
          const isTrace = state.tracePages.has(n.pageId) && state.tracePages.has(c.pageId);
          const tx = c._x + nodeW / 2;
          const ty = c._y;
          edges.push(`<path d="M ${cx} ${by} C ${cx} ${by + 28}, ${tx} ${ty - 28}, ${tx} ${ty}" fill="none" stroke="${isTrace ? "#f59e0b" : "#334155"}" stroke-width="${isTrace ? 2.4 : 1.3}" />`);
          const edge = n.edges && n.edges[i];
          if (edge && n.children.length <= 16) {
            const lx = (cx + tx) / 2;
            const ly = (by + ty) / 2;
            const label = edge.sepKey.length > 10 ? edge.sepKey.slice(0, 9) + "…" : edge.sepKey;
            const lw = Math.max(24, label.length * 6.2 + 10);
            edges.push(`<rect x="${lx - lw / 2}" y="${ly - 9}" width="${lw}" height="14" rx="4" fill="#090c12" stroke="${isTrace ? "#f59e0b" : "#253042"}" stroke-width="0.9" />`);
            edges.push(`<text x="${lx}" y="${ly + 1}" text-anchor="middle" fill="${isTrace ? "#fcd34d" : "#94a3b8"}" font-size="9.5" font-family="ui-monospace,monospace">${esc(label)}</text>`);
          }
          emit(c);
        });
      }
      const isTrace = state.tracePages.has(n.pageId);
      const isNew = changedSet.has(n.pageId);
      const stroke = isTrace ? "#f59e0b" : isNew ? "#22c55e" : n.type === "internal" ? "rgba(245,158,11,0.55)" : "rgba(96,165,250,0.5)";
      const accent = n.type === "internal" ? "#f59e0b" : "#60a5fa";
      const fillPct = Math.min(100, Math.round((n.usedBytes / n.capacity) * 100));
      const range = n.firstKey === n.lastKey ? n.firstKey : `${n.firstKey} .. ${n.lastKey}`;
      const shortRange = range.length > 22 ? range.slice(0, 21) + "…" : range;

      nodes.push(`
        <g class="tree-node" data-open-page="${n.pageId}" transform="translate(${n._x},${n._y})">
          <rect class="node-bg" width="${nodeW}" height="${nodeH}" rx="7" fill="#141b26" stroke="${stroke}" stroke-width="${isTrace || isNew ? 2 : 1.2}" />
          <rect x="0" y="0" width="${nodeW}" height="4" rx="2" fill="${accent}" />
          <text x="9" y="21" fill="#e6edf5" font-size="11.5" font-weight="700" font-family="ui-monospace,monospace">#${n.pageId} · ${n.type.toUpperCase()}</text>
          <text x="${nodeW - 9}" y="21" text-anchor="end" fill="#94a3b8" font-size="10.5" font-family="ui-monospace,monospace">${n.nkeys}k</text>
          <text x="9" y="38" fill="#cbd5e1" font-size="10" font-family="ui-monospace,monospace">${esc(shortRange)}</text>
          <rect x="9" y="48" width="${nodeW - 18}" height="5" rx="2.5" fill="#253042" />
          <rect x="9" y="48" width="${Math.max(3, Math.round(((nodeW - 18) * fillPct) / 100))}" height="5" rx="2.5" fill="${accent}" />
          <text x="${nodeW - 9}" y="61" text-anchor="end" fill="#64748b" font-size="9" font-family="ui-monospace,monospace">${n.usedBytes}/${n.capacity} B (${fillPct}%)</text>
        </g>`);
    }
    emit(root);

    svg.setAttribute("width", totalW);
    svg.setAttribute("height", totalH);
    svg.setAttribute("viewBox", `0 0 ${totalW} ${totalH}`);
    svg.style.transform = `scale(${state.treeZoom})`;
    svg.innerHTML = edges.join("") + nodes.join("");
    svg.querySelectorAll("[data-open-page]").forEach((g) =>
      g.addEventListener("click", () => openPageDrawer(Number(g.dataset.openPage)))
    );
  }

  function setTreeZoom(z) {
    state.treeZoom = Math.max(0.4, Math.min(2, z));
    $("treeZoomLabel").textContent = `${Math.round(state.treeZoom * 100)}%`;
    $("treeSvg").style.transform = `scale(${state.treeZoom})`;
  }
  $("btnTreeZoomIn").addEventListener("click", () => setTreeZoom(state.treeZoom + 0.15));
  $("btnTreeZoomOut").addEventListener("click", () => setTreeZoom(state.treeZoom - 0.15));
  $("btnTreeReset").addEventListener("click", () => setTreeZoom(1));

  // MVCC Snapshots
  function renderSnapshots() {
    const snaps = state.snapshots || [];
    const banner = $("mvccBanner");
    banner.classList.toggle("paused", snaps.length > 0);
    $("mvccDot").className = `dot ${snaps.length > 0 ? "dot-warn" : "dot-ok"}`;
    $("mvccBannerText").textContent = snaps.length > 0
      ? `${snaps.length} live snapshot(s) pinned — writer CANNOT reuse freed pages and is appending new pages until readers release.`
      : `0 active snapshots — writer is free to reuse pages from the reusable free list.`;

    const grid = $("snapGrid");
    if (!snaps.length) {
      grid.innerHTML = `<div class="muted" style="font-size:12px">No pinned snapshots. Click <strong>Pin Live Snapshot</strong>, then mutate keys to watch the snapshot stay frozen while the file grows.</div>`;
      return;
    }
    grid.innerHTML = snaps.map((s) => `
      <div class="snap-card">
        <div class="snap-card-head">
          <strong class="mono">${esc(s.label)}</strong>
          <span class="badge badge-fallback">${esc(s.createdAt)}</span>
        </div>
        <div class="mono muted" style="font-size:11.5px">root #${s.root} · npages ${s.pages} · ${s.keyCount} keys</div>
        <div class="btn-row">
          <button class="btn btn-sm" data-compare="${s.id}">Compare vs Live</button>
          <button class="btn btn-sm btn-danger" data-release="${s.id}">Release</button>
        </div>
      </div>`).join("");
    grid.querySelectorAll("[data-compare]").forEach((b) =>
      b.addEventListener("click", () => compareSnapshot(Number(b.dataset.compare)))
    );
    grid.querySelectorAll("[data-release]").forEach((b) =>
      b.addEventListener("click", async () => {
        const res = await api(`/api/snapshots/${b.dataset.release}`, { method: "DELETE" });
        state.snapshots = res.snapshots;
        state.info = res.info;
        if (state.comparingSnapId === Number(b.dataset.release)) {
          $("snapCompareCard").hidden = true;
          state.comparingSnapId = null;
        }
        renderAll();
        toast("Snapshot released — reuse resumes once reader count hits 0");
      })
    );
  }

  $("btnPinSnap").addEventListener("click", async () => {
    try {
      const res = await api("/api/snapshots", { method: "POST", body: JSON.stringify({}) });
      state.snapshots = res.snapshots;
      state.info = res.info;
      renderAll();
      toast(`Pinned snapshot ${res.snapshot.label} (root #${res.snapshot.root})`);
    } catch (err) {
      toast(err.message, "err");
    }
  });

  $("btnMvccMutate").addEventListener("click", async () => {
    try {
      const res = await api("/api/seed", {
        method: "POST",
        body: JSON.stringify({ count: 10, prefix: "mvcc:", valueSize: 48, overwrite: true }),
      });
      state.info = res.info;
      state.lastDiff = res.diff;
      state.history.unshift(res.diff);
      renderAll();
      if (state.comparingSnapId) compareSnapshot(state.comparingSnapId);
      toast(`Wrote 10 mutations — appended ${res.diff.appendedPages.length} pages, reused ${res.diff.reusedPages.length}`);
    } catch (err) {
      toast(err.message, "err");
    }
  });

  async function compareSnapshot(id) {
    state.comparingSnapId = id;
    const [snapData, liveData] = await Promise.all([
      api(`/api/snapshots/${id}/keys`),
      api("/api/keys?limit=1000"),
    ]);
    const snapMap = new Map(snapData.pairs.map((p) => [p.key, p.value]));
    const liveMap = new Map(liveData.pairs.map((p) => [p.key, p.value]));
    const allKeys = Array.from(new Set([...snapMap.keys(), ...liveMap.keys()])).sort();
    let added = 0, mod = 0, del = 0;
    const rows = allKeys.map((k) => {
      const sv = snapMap.get(k);
      const lv = liveMap.get(k);
      if (sv === undefined) { added++; return { k, status: "added in live", cls: "diff-add", sv: "—", lv }; }
      if (lv === undefined) { del++; return { k, status: "deleted in live", cls: "diff-del", sv, lv: "—" }; }
      if (sv !== lv) { mod++; return { k, status: "modified", cls: "diff-mod", sv, lv }; }
      return { k, status: "unchanged", cls: "", sv, lv };
    });
    rows.sort((a, b) => (a.cls ? 0 : 1) - (b.cls ? 0 : 1));
    $("snapCompareCard").hidden = false;
    $("snapCompareTitle").textContent = `Snapshot #${id} (root #${snapData.root}) vs Live (root #${liveData.root})`;
    $("snapCompareDesc").textContent = `${added} added · ${mod} modified · ${del} deleted · ${allKeys.length - added - mod - del} unchanged`;
    $("snapCompareTbody").innerHTML = rows.slice(0, 120).map((r) => `
      <tr class="${r.cls}">
        <td class="mono">${esc(r.k)}</td>
        <td>${esc(r.status)}</td>
        <td class="mono val-cell">${esc(r.sv)}</td>
        <td class="mono val-cell">${esc(r.lv)}</td>
      </tr>`).join("") || `<tr><td colspan="4" class="muted">Both views are empty.</td></tr>`;
  }
  $("btnCloseCompare").addEventListener("click", () => {
    $("snapCompareCard").hidden = true;
    state.comparingSnapId = null;
  });

  // SSE helper
  async function readSSE(url, handlers) {
    const res = await fetch(url, { method: "POST" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buf = "";
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true });
      const parts = buf.split("\n\n");
      buf = parts.pop();
      for (const chunk of parts) {
        let ev = "message";
        let data = "";
        for (const line of chunk.split("\n")) {
          if (line.startsWith("event:")) ev = line.slice(6).trim();
          else if (line.startsWith("data:")) data += line.slice(5).trim();
        }
        if (handlers[ev] && data) handlers[ev](JSON.parse(data));
      }
    }
  }

  // Crash Lab 1: Real SIGKILL loop
  $("btnRunCrashDemo").addEventListener("click", async () => {
    const btn = $("btnRunCrashDemo");
    const n = Number($("crashN").value) || 12;
    btn.disabled = true;
    const log = $("crashDemoLog");
    log.textContent = `Starting ${n} SIGKILL iterations…\n`;
    $("crashProgressWrap").hidden = false;
    $("crashProgressFill").style.width = "0%";
    $("crashProgressText").textContent = `0 / ${n}`;
    try {
      await readSSE(`/api/crash/demo?n=${n}`, {
        kill: (d) => {
          const pct = Math.round((d.iteration / d.total) * 100);
          $("crashProgressFill").style.width = `${pct}%`;
          $("crashProgressText").textContent = `${d.iteration} / ${d.total}`;
          const ok = d.intact && d.verifyOk ? "✓ sound" : "✗ FAIL";
          log.textContent += `kill ${String(d.iteration).padStart(2)}: ${d.acked} acked, ${d.inTree} in tree, ${d.pages} pages, killed @${d.killMs}ms — ${ok}\n`;
          log.scrollTop = log.scrollHeight;
        },
        done: (d) => {
          log.textContent += `\nDONE: ${d.kills} SIGKILLs, ${d.acked} acknowledged writes survived, ${d.elapsedMs} ms\n`;
          toast(`${d.kills} SIGKILLs survived (${d.acked} writes intact)`);
        },
        error: (d) => {
          log.textContent += `\nERROR: ${d.error}\n`;
          toast(d.error, "err");
        },
      });
    } catch (err) {
      toast(err.message, "err");
    } finally {
      btn.disabled = false;
    }
  });

  // Crash Lab 2: Torn Meta
  $("btnRunTorn").addEventListener("click", async () => {
    const target = $("tornTarget").value;
    $("btnRunTorn").disabled = true;
    try {
      const r = await api("/api/crash/torn", { method: "POST", body: JSON.stringify({ target }) });
      const tornSlot = r.corruptedSlot === 0 ? r.tornMetaA : r.tornMetaB;
      const goodSlot = r.fallbackSlot === 0 ? r.tornMetaA : r.tornMetaB;
      const letter = (s) => (s === 0 ? "A" : "B");
      $("tornResult").innerHTML = `
        <div>Flipped byte at offset <code>${r.corruptedOffset}</code> of <strong>Slot ${letter(r.corruptedSlot)}</strong> (<code>${r.beforeByteHex}</code> → <code>${r.afterByteHex}</code>).</div>
        <div class="torn-stages">
          <div class="torn-stage bad">
            <div style="font-weight:700" class="accent-red">✗ Torn Slot ${letter(r.corruptedSlot)} (raw file)</div>
            <div class="mono" style="margin-top:4px;font-size:11px">
              magic: ${esc(tornSlot.rawMagic)}<br>
              seq: ${tornSlot.seq}<br>
              CRC: ${esc(tornSlot.storedCrc)} vs ${esc(tornSlot.computedCrc)}<br>
              reason: ${esc(tornSlot.reason)}
            </div>
          </div>
          <div class="torn-stage good">
            <div style="font-weight:700" class="accent-green">✓ Fallback Slot ${letter(r.fallbackSlot)} (Open recovered)</div>
            <div class="mono" style="margin-top:4px;font-size:11px">
              seq: ${r.recoveredSeq} (root #${r.recoveredRoot})<br>
              keys: ${r.recoveredKeys} · verify: ${r.verifyOk ? "OK" : "FAIL"}<br>
              prev key "base-09": ${r.prevKeyPresent ? "present ✓" : "missing"}<br>
              uncommitted "${esc(r.lostKey)}": ${r.lostKeyPresent ? "present" : "cleanly rolled back"}<br>
              CRC: ${esc(goodSlot.storedCrc)} ✓
            </div>
          </div>
        </div>
      `;
    } catch (err) {
      toast(err.message, "err");
    } finally {
      $("btnRunTorn").disabled = false;
    }
  });

  // Crash Lab 3: Every commit point
  $("btnRunCrashPoints").addEventListener("click", async () => {
    const btn = $("btnRunCrashPoints");
    btn.disabled = true;
    $("crashPointsTbody").innerHTML = `<tr><td colspan="8" class="muted">Running deterministic sweep across every commit point…</td></tr>`;
    try {
      const res = await api("/api/crash/points", { method: "POST", body: JSON.stringify({}) });
      $("crashPointsTbody").innerHTML = res.results.map((r) => `
        <tr>
          <td class="mono muted">${r.pointIndex}</td>
          <td class="mono">${esc(r.pointName)}</td>
          <td class="mono">Slot ${r.recoveredSlot === 0 ? "A" : "B"} (p${r.recoveredSlot})</td>
          <td class="mono">${r.baseSeq} → <strong>${r.recoveredSeq}</strong></td>
          <td class="mono">${r.baseKeys} → <strong>${r.recoveredKeys}</strong></td>
          <td>${r.crashKeySaved ? `<span class="badge badge-active">committed</span>` : `<span class="badge badge-fallback">rolled back</span>`}</td>
          <td class="${r.ackedAllIntact ? "accent-green" : "accent-red"}">${r.ackedAllIntact ? "✓ 40/40" : "✗ lost"}</td>
          <td class="${r.verifyOk ? "accent-green" : "accent-red"}">${r.verifyOk ? "✓ sound" : esc(r.verifyError)}</td>
        </tr>`).join("");
      toast(`Tested ${res.results.length} commit points — all recovered cleanly`);
    } catch (err) {
      toast(err.message, "err");
    } finally {
      btn.disabled = false;
    }
  });

  // Reuse Benchmark
  $("btnRunBench").addEventListener("click", async () => {
    const btn = $("btnRunBench");
    const keys = Number($("benchKeys").value) || 150;
    const rounds = Number($("benchRounds").value) || 8;
    btn.disabled = true;
    state.benchRounds = [];
    $("benchTbody").innerHTML = "";
    $("benchSummary").innerHTML = `<span class="muted">Running ${keys} keys × ${rounds} rewrite rounds…</span>`;
    try {
      await readSSE(`/api/bench/reuse?keys=${keys}&rounds=${rounds}`, {
        round: (r) => {
          state.benchRounds.push(r);
          renderBench();
        },
        done: (d) => {
          const first = state.benchRounds[0];
          const last = state.benchRounds[state.benchRounds.length - 1];
          if (first && last) {
            const ratio = (last.estNoReuseBytes / last.fileBytes).toFixed(1);
            $("benchSummary").innerHTML = `
              <span class="diff-tag good">Actual: ${fmtBytes(first.fileBytes)} → ${fmtBytes(last.fileBytes)} (${last.pages} pages)</span>
              <span class="diff-tag warn">Est. without free list: ${fmtBytes(last.estNoReuseBytes)} (~${ratio}× larger)</span>
              <span class="diff-tag muted">elapsed ${d.elapsedMs} ms</span>
            `;
          }
          toast("Reuse benchmark complete");
        },
        error: (d) => toast(d.error, "err"),
      });
    } catch (err) {
      toast(err.message, "err");
    } finally {
      btn.disabled = false;
    }
  });

  function renderBench() {
    const rows = state.benchRounds;
    $("benchTbody").innerHTML = rows.map((r) => `
      <tr>
        <td class="mono">${r.round} (${esc(r.label)})</td>
        <td class="mono num accent-teal"><strong>${fmtBytes(r.fileBytes)}</strong></td>
        <td class="mono num accent-orange">${fmtBytes(r.estNoReuseBytes)}</td>
        <td class="mono num">${r.pages}</td>
        <td class="mono num">${r.freePages}</td>
        <td class="mono num">${r.pendingPages}</td>
        <td class="mono num">${r.chainPages}</td>
        <td class="mono num">${r.treeHeight}</td>
        <td class="${r.verifyOk ? "accent-green" : "accent-red"}">${r.verifyOk ? "✓" : "✗"}</td>
      </tr>`).join("");

    const svg = $("benchChart");
    if (!rows.length) { svg.innerHTML = ""; return; }
    const W = 820, H = 260, padL = 70, padR = 24, padT = 24, padB = 34;
    const maxY = Math.max(...rows.map((r) => Math.max(r.fileBytes, r.estNoReuseBytes))) * 1.12 || 4096;
    const maxX = Math.max(1, rows.length - 1);
    const sx = (i) => padL + (i / maxX) * (W - padL - padR);
    const sy = (v) => H - padB - (v / maxY) * (H - padT - padB);

    const grid = [0, 0.25, 0.5, 0.75, 1].map((t) => {
      const y = sy(maxY * t);
      return `<line x1="${padL}" y1="${y}" x2="${W - padR}" y2="${y}" stroke="#1f2937" stroke-width="1" />
              <text x="${padL - 8}" y="${y + 4}" text-anchor="end" fill="#64748b" font-size="10.5" font-family="ui-monospace,monospace">${fmtBytes(Math.round(maxY * t))}</text>`;
    }).join("");

    const actualPts = rows.map((r, i) => `${sx(i)},${sy(r.fileBytes)}`).join(" ");
    const estPts = rows.map((r, i) => `${sx(i)},${sy(r.estNoReuseBytes)}`).join(" ");
    const xLabels = rows.map((r, i) => `<text x="${sx(i)}" y="${H - 12}" text-anchor="middle" fill="#64748b" font-size="10.5" font-family="ui-monospace,monospace">r${r.round}</text>`).join("");

    svg.innerHTML = `
      ${grid}
      <polyline points="${estPts}" fill="none" stroke="#fb923c" stroke-width="2.2" stroke-dasharray="6 4" />
      <polyline points="${actualPts}" fill="none" stroke="#14b8a6" stroke-width="3" />
      ${rows.map((r, i) => `<circle cx="${sx(i)}" cy="${sy(r.fileBytes)}" r="3.5" fill="#14b8a6" />`).join("")}
      ${rows.map((r, i) => `<circle cx="${sx(i)}" cy="${sy(r.estNoReuseBytes)}" r="3" fill="#fb923c" />`).join("")}
      ${xLabels}
      <rect x="${padL + 10}" y="${padT}" width="12" height="3" fill="#14b8a6" />
      <text x="${padL + 28}" y="${padT + 5}" fill="#e6edf5" font-size="11">Actual file size (with free list)</text>
      <rect x="${padL + 230}" y="${padT}" width="12" height="3" fill="#fb923c" />
      <text x="${padL + 248}" y="${padT + 5}" fill="#fdba74" font-size="11">Est. append-only (no free list)</text>
    `;
  }

  // Commit Log
  function renderLog() {
    const tb = $("logTbody");
    if (!state.history.length) {
      tb.innerHTML = `<tr><td colspan="11" class="muted">No commits recorded yet.</td></tr>`;
      return;
    }
    const slot = (s) => (s === 0 ? "A" : s === 1 ? "B" : "?");
    tb.innerHTML = state.history.map((d) => {
      const db = d.fileSizeAfter - d.fileSizeBefore;
      return `
        <tr>
          <td class="mono muted">${esc(d.timestamp)}</td>
          <td><span class="diff-tag op">${esc(d.op)}</span></td>
          <td class="mono">${esc(d.key || "—")}</td>
          <td class="mono">${d.seqBefore}→${d.seqAfter}</td>
          <td class="mono">${slot(d.slotBefore)}→${slot(d.slotAfter)}</td>
          <td class="mono">#${d.rootBefore}→#${d.rootAfter}</td>
          <td class="mono">${d.pagesBefore}→${d.pagesAfter}</td>
          <td class="mono"><span class="accent-teal">${d.reusedPages.length}</span> / <span class="accent-amber">${d.appendedPages.length}</span></td>
          <td class="mono"><span class="accent-orange">${d.newPending.length}</span> / ${d.promotedPages.length}</td>
          <td class="mono num ${db === 0 ? "accent-teal" : "accent-amber"}">${db === 0 ? "0 B" : (db > 0 ? "+" : "") + fmtBytes(db)}</td>
          <td class="mono num muted">${(d.durationMicros / 1000).toFixed(2)} ms</td>
        </tr>`;
    }).join("");
  }

  // Init
  refreshState().then(() => loadKeys()).catch((err) => toast(err.message, "err"));
})();
