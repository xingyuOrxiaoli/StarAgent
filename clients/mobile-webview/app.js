// AgentHarness mobile WebView panel: same HTTP + SSE contract as the PC side panel.
// Android container may inject window.HarnessBridge = { getConfig: () => ({ baseURL, token }) }.
(function () {
  const $ = (id) => document.getElementById(id);
  const el = {
    base: $("base"), token: $("token"), startUrl: $("startUrl"),
    instruction: $("instruction"), start: $("start"), stop: $("stop"),
    trace: $("trace"), log: $("log"), status: $("status"),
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
        }
      });
    });

    source.onerror = () => {
      // EventSource retries automatically; server resumes via Last-Event-ID.
      setStatus("SSE 重连中（续传）");
      append("SSE 断开，正在按 Last-Event-ID 自动续传", "meta");
    };
  }

  el.start.addEventListener("click", async () => {
    const instruction = el.instruction.value.trim();
    if (!instruction) return append("请输入任务描述", "meta");
    el.log.textContent = "";
    el.stop.disabled = false;
    el.trace.disabled = true;
    setStatus("执行中");
    try {
      const resp = await fetch(baseURL() + "/tasks", {
        method: "POST",
        headers: Object.assign({ "Content-Type": "application/json" }, authHeaders()),
        body: JSON.stringify({
          session_id: el.sessionID || "mobile-webview",
          instruction,
          start_url: el.startUrl.value.trim() || undefined,
        }),
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
      const data = await resp.json();
      currentTask = data.task_id;
      el.trace.disabled = false;
      append("任务已创建: " + currentTask + (data.status === "already_running" ? "（已运行）" : ""), "meta");
      subscribe(currentTask);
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
      const resp = await fetch(baseURL() + "/tasks/" + encodeURIComponent(currentTask) + "/cancel", {
        method: "POST", headers: authHeaders(),
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
      append("已发送取消请求", "meta");
    } catch (err) {
      append("取消失败: " + err.message, "error");
    }
    closeSource();
    el.stop.disabled = true;
    setStatus("已停止");
  });

  el.trace.addEventListener("click", async () => {
    if (!currentTask) return;
    try {
      const resp = await fetch(baseURL() + "/tasks/" + encodeURIComponent(currentTask) + "/trace", {
        headers: authHeaders(),
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
      const data = await resp.json();
      append("--- trace 回放（" + (data.steps || []).length + " 步）---", "meta");
      (data.steps || []).forEach((s) => {
        append("#" + s.step_seq + " [" + s.phase + "] " + (s.decision || s.error || "") +
          " model=" + (s.model || "-") + " route=" + (s.route || "-") +
          " tokens=" + (s.tokens_in + s.tokens_out) + " cost=¥" + s.cost_cny);
      });
    } catch (err) {
      append("trace 读取失败: " + err.message, "error");
    }
  });

  applyBridge();
})();
