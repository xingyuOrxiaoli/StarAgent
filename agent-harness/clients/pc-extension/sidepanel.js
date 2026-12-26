// AgentHarness PC side panel: local HTTP + SSE control plane.
(() => {
  const $ = (id) => document.getElementById(id);
  const el = {
    base: $("base"), token: $("token"), toggleToken: $("toggleToken"),
    settings: $("settings"), probe: $("probe"), probeDot: $("probeDot"),
    theme: $("theme"), status: $("status"), pageInfo: $("pageInfo"),
    instruction: $("instruction"), charCount: $("charCount"),
    start: $("start"), stop: $("stop"), trace: $("trace"), clearLog: $("clearLog"),
    usageTask: $("usageTask"), uTokens: $("uTokens"), uCost: $("uCost"),
    uSteps: $("uSteps"), uBar: $("uBar"), uPercent: $("uPercent"),
    log: $("log"), autoScroll: $("autoScroll"), copyLog: $("copyLog"),
    history: $("history"), historySearch: $("historySearch"),
    historyFilter: $("historyFilter"), refreshHistory: $("refreshHistory"),
    toast: $("toast"),
  };

  let source = null;
  let currentTask = null;
  let currentURL = "";
  let historyCache = [];
  let logLines = [];
  let toastTimer = null;

  const STATUS_MAP = {
    "就绪": ["badge-idle", "就绪"],
    "执行中": ["badge-running", "执行中"],
    "已完成": ["badge-success", "已完成"],
    "执行失败": ["badge-error", "执行失败"],
    "已停止": ["badge-warn", "已停止"],
    "SSE 重连中": ["badge-warn", "重连中"],
    "流已结束": ["badge-warn", "流已结束"],
    "连接失败": ["badge-error", "连接失败"],
    "限流等待": ["badge-warn", "限流等待"],
  };

  function setStatus(text) {
    const [cls, label] = STATUS_MAP[text] || ["badge-idle", text];
    el.status.className = "badge " + cls;
    el.status.textContent = label;
  }

  function toast(msg, isError) {
    el.toast.textContent = msg;
    el.toast.className = "toast show" + (isError ? " error" : "");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.toast.className = "toast"; }, 2800);
  }

  function baseURL() {
    return el.base.value.trim().replace(/\/+$/, "");
  }

  function authHeaders() {
    const token = el.token.value.trim();
    return token ? { Authorization: "Bearer " + token } : {};
  }

  function storage() {
    try { return chrome.storage.local; } catch (_) { return null; }
  }

  async function loadPrefs() {
    const s = storage();
    if (s) {
      const data = await s.get(["base", "token", "theme"]);
      if (data.base) el.base.value = data.base;
      if (data.token) el.token.value = data.token;
      if (data.theme) document.documentElement.dataset.theme = data.theme;
    } else {
      el.base.value = localStorage.getItem("harness_base") || el.base.value;
      el.token.value = localStorage.getItem("harness_token") || "";
      const t = localStorage.getItem("harness_theme");
      if (t) document.documentElement.dataset.theme = t;
    }
  }

  async function savePref(key, value) {
    const s = storage();
    if (s) await s.set({ [key]: value });
    else localStorage.setItem("harness_" + key, value);
  }

  async function detectPage() {
    try {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      currentURL = tab && /^https?:\/\//i.test(tab.url || "") ? tab.url : "";
      el.pageInfo.textContent = currentURL
        ? currentURL + "（未填 start_url 时自动作为起点）"
        : "当前标签页无 http(s) 网址，可在服务端指定 start_url";
      el.pageInfo.title = currentURL;
    } catch (_) {
      el.pageInfo.textContent = "无法读取标签页，请在指令中说明目标网页";
    }
  }

  async function api(path, options) {
    const init = Object.assign({}, options || {});
    init.headers = Object.assign({ "Content-Type": "application/json" }, authHeaders(), init.headers || {});
    const resp = await fetch(baseURL() + path, init);
    if (!resp.ok) {
      let msg = "HTTP " + resp.status;
      let body = null;
      try { body = await resp.json(); } catch (_) { /* keep status text */ }
      if (body && body.error) msg = body.error + (body.code ? " [" + body.code + "]" : "");
      if (resp.status === 429) {
        const sec = Number(resp.headers.get("Retry-After") || (body && body.retry_after_sec) || 1);
        const dim = body && body.dimension ? "（" + body.dimension + "）" : "";
        const err = new Error("服务繁忙，请 " + sec + " 秒后重试" + dim);
        err.status = 429;
        err.retryAfter = sec;
        throw err;
      }
      throw new Error(msg);
    }
    return resp.json();
  }

  function appendLog(tag, text, cls) {
    const empty = el.log.querySelector(".empty");
    if (empty) empty.remove();
    const row = document.createElement("div");
    row.className = "line" + (cls ? " " + cls : "");
    const time = document.createElement("span");
    time.className = "line-time";
    time.textContent = new Date().toLocaleTimeString("zh-CN", { hour12: false });
    const label = document.createElement("span");
    label.className = "line-tag";
    label.textContent = tag;
    const body = document.createElement("span");
    body.className = "line-body";
    body.textContent = text;
    row.append(time, label, body);
    el.log.appendChild(row);
    logLines.push("[" + tag + "] " + text);
    if (el.autoScroll.checked) el.log.scrollTop = el.log.scrollHeight;
  }

  function clearLog() {
    el.log.textContent = "";
    logLines = [];
    appendLog("system", "日志已清空", "meta");
  }

  function updateUsage(data) {
    if (!data || !data.used) return;
    const used = data.used;
    const budget = data.budget || {};
    el.uTokens.textContent = Number(used.tokens_used || 0).toLocaleString("zh-CN");
    el.uCost.textContent = "¥" + Number(used.cost_cny || 0).toFixed(4);
    el.uSteps.textContent = (used.steps || 0) + " / " + (budget.max_steps || "—");
    const pct = budget.max_tokens ? Math.min(100, (used.tokens_used / budget.max_tokens) * 100) : 0;
    el.uBar.style.width = pct.toFixed(1) + "%";
    el.uBar.classList.toggle("high", pct >= 80);
    el.uPercent.textContent = pct.toFixed(0) + "%";
  }

  async function refreshUsage(taskID) {
    if (!taskID) return;
    try {
      updateUsage(await api("/tasks/" + encodeURIComponent(taskID) + "/usage"));
    } catch (_) { /* task may not have a ledger entry yet */ }
  }

  function closeSource() {
    if (source) { source.close(); source = null; }
  }

  function subscribe(taskID) {
    closeSource();
    const token = encodeURIComponent(el.token.value.trim());
    source = new EventSource(baseURL() + "/tasks/" + encodeURIComponent(taskID) + "/events?token=" + token);
    ["step", "snapshot", "result", "error"].forEach((type) => {
      source.addEventListener(type, (e) => {
        let evt;
        try { evt = JSON.parse(e.data); } catch (_) { evt = { message: e.data }; }
        const text = evt.message || evt.result || "";
        appendLog(type, text, type === "error" ? "error" : (type === "result" ? "result" : type === "snapshot" ? "snapshot" : ""));
        if (type === "result" || type === "error") {
          closeSource();
          el.stop.disabled = true;
          setStatus(type === "result" ? "已完成" : "执行失败");
          refreshUsage(taskID);
          refreshHistory();
          toast(type === "result" ? "任务执行完成" : "任务执行失败", type === "error");
        }
      });
    });
    source.onerror = () => {
      if (source && source.readyState === EventSource.CLOSED) {
        setStatus("流已结束");
        appendLog("system", "SSE 已结束（缓冲过期可在历史任务中回看 trace）", "meta");
      } else {
        setStatus("SSE 重连中");
        appendLog("system", "SSE 断开，正在按 Last-Event-ID 自动续传", "meta");
      }
    };
  }

  function statusBadge(status) {
    const map = { succeeded: "成功", failed: "失败", running: "运行中", cancelled: "已取消", created: "已创建" };
    return map[status] || status;
  }

  async function showTrace(taskID) {
    const data = await api("/tasks/" + encodeURIComponent(taskID) + "/trace");
    const steps = data.steps || [];
    appendLog("trace", "--- " + taskID + "（" + steps.length + " 步）---", "meta");
    steps.forEach((s) => {
      const tokens = (s.tokens_in || 0) + (s.tokens_out || 0);
      appendLog("#" + s.step_seq,
        (s.decision || s.error || "") + " · " + (s.phase || "-") +
        " · model=" + (s.model || "-") + " route=" + (s.route || "-") +
        " tokens=" + tokens + " cost=¥" + Number(s.cost_cny || 0).toFixed(4));
    });
    refreshUsage(taskID);
  }

  function renderHistory() {
    const q = el.historySearch.value.trim().toLowerCase();
    const filter = el.historyFilter.value;
    const list = historyCache.filter((t) => {
      if (filter !== "all" && t.status !== filter) return false;
      if (!q) return true;
      return (t.instruction || "").toLowerCase().includes(q) || (t.task_id || "").toLowerCase().includes(q);
    });
    el.history.textContent = "";
    if (!list.length) {
      const empty = document.createElement("div");
      empty.className = "empty";
      empty.textContent = historyCache.length ? "没有匹配的历史任务" : "暂无历史任务";
      el.history.appendChild(empty);
      return;
    }
    list.forEach((t) => {
      const row = document.createElement("div");
      row.className = "hist-item" + (t.task_id === currentTask ? " active" : "");
      row.tabIndex = 0;
      const main = document.createElement("div");
      main.className = "hist-main";
      const title = document.createElement("span");
      title.className = "hist-title";
      title.textContent = t.instruction || t.task_id;
      const sub = document.createElement("span");
      sub.className = "hist-sub";
      sub.textContent = (t.task_id || "") + (t.updated_at ? " · " + t.updated_at.slice(5, 16).replace("T", " ") : "");
      main.append(title, sub);
      const state = document.createElement("span");
      state.className = "hist-state " + (t.status || "created");
      state.textContent = statusBadge(t.status);
      row.append(main, state);
      row.addEventListener("click", () => {
        currentTask = t.task_id;
        el.trace.disabled = false;
        showTrace(t.task_id).catch((err) => toast("trace 读取失败: " + err.message, true));
      });
      row.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") { e.preventDefault(); row.click(); }
      });
      el.history.appendChild(row);
    });
  }

  async function refreshHistory() {
    try {
      const data = await api("/tasks?limit=50");
      historyCache = data.tasks || [];
      renderHistory();
    } catch (err) {
      el.history.textContent = "";
      const empty = document.createElement("div");
      empty.className = "empty";
      empty.textContent = "历史读取失败: " + err.message;
      el.history.appendChild(empty);
    }
  }

  async function probe() {
    try {
      const resp = await fetch(baseURL() + "/healthz?probe=ready", { headers: authHeaders() });
      el.probeDot.className = "dot " + (resp.ok ? "on" : "off");
      toast(resp.ok ? "本机服务就绪" : "本机服务未就绪", !resp.ok);
    } catch (_) {
      el.probeDot.className = "dot off";
      toast("无法连接本机服务，请检查地址与启动状态", true);
    }
  }

  async function copyText(text, label) {
    try {
      await navigator.clipboard.writeText(text);
      toast(label + "已复制");
    } catch (_) {
      const ta = document.createElement("textarea");
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
      toast(label + "已复制");
    }
  }

  async function startTask() {
    const instruction = el.instruction.value.trim();
    if (!instruction) { toast("请输入任务描述", true); el.instruction.focus(); return; }
    if (!el.token.value.trim()) { toast("请填写本地 token（见 HARNESS_LOCAL_TOKEN）", true); el.settings.open = true; return; }
    if (!/^https?:\/\//i.test(baseURL())) { toast("服务端地址必须以 http(s):// 开头", true); return; }
    await savePref("base", baseURL());
    await savePref("token", el.token.value.trim());

    el.log.textContent = "";
    logLines = [];
    el.start.disabled = true;
    el.start.classList.add("loading");
    el.start.textContent = "提交中";
    el.stop.disabled = false;
    el.trace.disabled = true;
    setStatus("执行中");
    try {
      const data = await api("/tasks", {
        method: "POST",
        body: JSON.stringify({
          session_id: "pc-sidepanel",
          instruction,
          start_url: currentURL || undefined,
        }),
      });
      currentTask = data.task_id;
      el.trace.disabled = false;
      el.usageTask.textContent = currentTask;
      appendLog("system", "任务已创建: " + currentTask + (data.status === "already_running" ? "（已运行）" : ""), "meta");
      subscribe(currentTask);
      refreshHistory();
      refreshUsage(currentTask);
    } catch (err) {
      closeSource();
      el.stop.disabled = true;
      if (err.status === 429) {
        setStatus("限流等待");
        appendLog("error", "限流拒绝 (429): " + err.message + "；任务未入队，可直接重试", "error");
        toast(err.message, true);
      } else {
        setStatus("连接失败");
        appendLog("error", "提交失败: " + err.message, "error");
        toast("提交失败: " + err.message, true);
      }
    } finally {
      el.start.disabled = false;
      el.start.classList.remove("loading");
      el.start.textContent = "开始执行";
    }
  }

  async function stopTask() {
    if (!currentTask) return;
    try {
      await api("/tasks/" + encodeURIComponent(currentTask) + "/cancel", { method: "POST" });
      appendLog("system", "已发送取消请求", "meta");
    } catch (err) {
      appendLog("error", "取消失败: " + err.message, "error");
      toast("取消失败: " + err.message, true);
    }
    closeSource();
    el.stop.disabled = true;
    setStatus("已停止");
    refreshHistory();
  }

  // Event bindings
  el.instruction.addEventListener("input", () => {
    el.charCount.textContent = el.instruction.value.length + " / 4000";
  });
  el.instruction.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "Enter") { e.preventDefault(); startTask(); }
  });
  document.querySelectorAll("[data-example]").forEach((btn) => {
    btn.addEventListener("click", () => {
      el.instruction.value = btn.dataset.example;
      el.instruction.dispatchEvent(new Event("input"));
      el.instruction.focus();
    });
  });
  el.toggleToken.addEventListener("click", () => {
    const show = el.token.type === "password";
    el.token.type = show ? "text" : "password";
    el.toggleToken.textContent = show ? "隐藏" : "显示";
  });
  el.theme.addEventListener("click", async () => {
    const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
    document.documentElement.dataset.theme = next;
    await savePref("theme", next);
  });
  el.probe.addEventListener("click", probe);
  el.start.addEventListener("click", startTask);
  el.stop.addEventListener("click", stopTask);
  el.trace.addEventListener("click", () => {
    if (!currentTask) return;
    showTrace(currentTask).catch((err) => toast("trace 读取失败: " + err.message, true));
  });
  el.clearLog.addEventListener("click", clearLog);
  el.copyLog.addEventListener("click", () => copyText(logLines.join("\n"), "日志"));
  el.historySearch.addEventListener("input", renderHistory);
  el.historyFilter.addEventListener("change", renderHistory);
  el.refreshHistory.addEventListener("click", refreshHistory);
  el.base.addEventListener("change", () => savePref("base", baseURL()));

  (async () => {
    await loadPrefs();
    el.charCount.textContent = el.instruction.value.length + " / 4000";
    appendLog("system", "AgentHarness 控制台已就绪", "meta");
    await detectPage();
    await Promise.all([refreshHistory(), probe()]);
  })();
})();
