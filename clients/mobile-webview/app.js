// AgentHarness mobile WebView panel: same HTTP + SSE contract as the PC side panel.
// Android container may inject window.HarnessBridge = { getConfig: () => ({ baseURL, token }) }.
(function () {
  const $ = (id) => document.getElementById(id);
  const el = {
    base: $("base"), token: $("token"), startUrl: $("startUrl"),
    instruction: $("instruction"), start: $("start"), stop: $("stop"),
    trace: $("trace"), log: $("log"), status: $("status"), history: $("history"),
  };

  let source = null;
  let currentTask = null;

  function setStatus(text) { el.status.textContent = text; }

  function append(text, cls) {
    const row = document.createElement("div");
    row.className = "line" + (cls ? " " + cls : "");
    row.textContent = text;
    el.log.appendChild(row);
    el.log.scrollTop = el.log.scrollHeight;
  }

  function baseURL() {
    return el.base.value.trim().replace(/\/+$/, "");
  }

  function authHeaders() {
    return { Authorization: "Bearer " + el.token.value.trim() };
  }

  function persistConfig() {
    try {
      localStorage.setItem("harness_base", el.base.value.trim());
      localStorage.setItem("harness_token", el.token.value.trim());
    } catch (_) { /* WebView private mode may disallow storage */ }
  }

  function restoreConfig() {
    try {
      if (localStorage.getItem("harness_base")) el.base.value = localStorage.getItem("harness_base");
      if (localStorage.getItem("harness_token")) el.token.value = localStorage.getItem("harness_token");
    } catch (_) { /* ignore */ }
  }

  // Android WebView bridge injects local token/base without embedding secrets in HTML.
  function applyBridge() {
    const bridge = window.HarnessBridge;
    if (!bridge || typeof bridge.getConfig !== "function") return;
    try {
      const cfg = bridge.getConfig() || {};
      if (cfg.baseURL) el.base.value = cfg.baseURL;
      if (cfg.token) el.token.value = cfg.token;
      if (cfg.sessionID) el.sessionID = cfg.sessionID;
    } catch (err) {
      append("桥接配置读取失败: " + err.message, "meta");
    }
  }

  async function api(path, options) {
    const init = Object.assign({}, options || {});
    init.headers = Object.assign({ "Content-Type": "application/json" }, authHeaders(), init.headers || {});
    const resp = await fetch(baseURL() + path, init);
    if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
    return resp.json();
  }

  function closeSource() {
    if (source) { source.close(); source = null; }
  }

  function subscribe(taskID) {
    closeSource();
    const url = baseURL() + "/tasks/" + encodeURIComponent(taskID) +
      "/events?token=" + encodeURIComponent(el.token.value.trim());
    source = new EventSource(url);

    ["step", "snapshot", "result", "error"].forEach((type) => {
      source.addEventListener(type, (e) => {
        let evt;
        try { evt = JSON.parse(e.data); } catch (_) { evt = { message: e.data }; }
        const text = evt.message || evt.result || "";
        const cls = type === "error" ? "error" : (type === "result" ? "result" : "");
        append("[" + type + (evt.step_seq ? " #" + evt.step_seq : "") + "] " + text, cls);
        if (type === "result" || type === "error") {
          closeSource();
          el.stop.disabled = true;
          setStatus(type === "result" ? "已完成" : "执行失败");
          refreshHistory();
        }
      });
    });

    source.onerror = () => {
      if (source && source.readyState === EventSource.CLOSED) {
        setStatus("流已结束");
        append("SSE 已结束（缓冲过期可在历史任务中看 trace）", "meta");
      } else {
        setStatus("SSE 重连中");
        append("SSE 断开，正在按 Last-Event-ID 自动续传", "meta");
      }
    };
  }

  async function showTrace(taskID) {
    const data = await api("/tasks/" + encodeURIComponent(taskID) + "/trace");
    append("--- trace " + taskID + "（" + (data.steps || []).length + " 步）---", "meta");
    (data.steps || []).forEach((s) => {
      append("#" + s.step_seq + " [" + s.phase + "] " + (s.decision || s.error || "") +
        " model=" + (s.model || "-") + " route=" + (s.route || "-") +
        " tokens=" + (s.tokens_in + s.tokens_out) + " cost=¥" + s.cost_cny);
    });
  }

  async function refreshHistory() {
    try {
      const data = await api("/tasks?limit=20");
      el.history.textContent = "";
      (data.tasks || []).forEach((t) => {
        const row = document.createElement("div");
        row.className = "hist-item";
        const id = document.createElement("span");
        id.className = "hist-id";
        id.textContent = (t.instruction || t.task_id).slice(0, 40);
        const st = document.createElement("span");
        st.className = "hist-status";
        st.textContent = t.status;
        row.append(id, st);
        row.addEventListener("click", () => {
          showTrace(t.task_id).catch((err) => append("trace 读取失败: " + err.message, "error"));
        });
        el.history.appendChild(row);
      });
      if (!el.history.childElementCount) el.history.textContent = "暂无历史任务";
    } catch (err) {
      el.history.textContent = "历史读取失败: " + err.message;
    }
  }

  el.start.addEventListener("click", async () => {
    const instruction = el.instruction.value.trim();
    if (!instruction) return append("请输入任务描述", "meta");
    persistConfig();
    el.log.textContent = "";
    el.stop.disabled = false;
    el.trace.disabled = true;
    setStatus("执行中");
    try {
      const data = await api("/tasks", {
        method: "POST",
        body: JSON.stringify({
          session_id: el.sessionID || "mobile-webview",
          instruction,
          start_url: el.startUrl.value.trim() || undefined,
        }),
      });
      currentTask = data.task_id;
      el.trace.disabled = false;
      append("任务已创建: " + currentTask + (data.status === "already_running" ? "（已运行）" : ""), "meta");
      subscribe(currentTask);
      refreshHistory();
    } catch (err) {
      closeSource();
      el.stop.disabled = true;
      setStatus("请求失败");
      append("请求失败: " + err.message, "error");
    }
  });

  el.stop.addEventListener("click", async () => {
    if (!currentTask) return;
    try {
      await api("/tasks/" + encodeURIComponent(currentTask) + "/cancel", { method: "POST" });
      append("已发送取消请求", "meta");
    } catch (err) {
      append("取消失败: " + err.message, "error");
    }
    closeSource();
    el.stop.disabled = true;
    setStatus("已停止");
    refreshHistory();
  });

  el.trace.addEventListener("click", () => {
    if (!currentTask) return;
    showTrace(currentTask).catch((err) => append("trace 读取失败: " + err.message, "error"));
  });

  restoreConfig();
  applyBridge();
  refreshHistory();
})();
