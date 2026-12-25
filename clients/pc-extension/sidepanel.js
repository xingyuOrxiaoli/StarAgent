// AgentHarness PC side panel: talks to local Go server over HTTP + SSE.
const BASE = "http://127.0.0.1:8080";
let source = null;
let currentTask = null;
let currentURL = "";

const $ = (id) => document.getElementById(id);
const log = (msg, cls) => {
  const row = document.createElement("div");
  if (cls) row.className = cls;
  row.textContent = msg;
  $("log").appendChild(row);
  $("log").scrollTop = $("log").scrollHeight;
};
const setStatus = (text) => { $("status").textContent = text; };

// Token is persisted locally so the panel stays usable across browser restarts.
async function loadToken() {
  try {
    const saved = await chrome.storage.local.get("token");
    if (saved.token) $("token").value = saved.token;
  } catch (_) {
    $("token").value = localStorage.getItem("harness_token") || "";
  }
}

async function saveToken(token) {
  try {
    await chrome.storage.local.set({ token });
  } catch (_) {
    localStorage.setItem("harness_token", token);
  }
}

async function detectPage() {
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    currentURL = tab && /^https?:\/\//i.test(tab.url || "") ? tab.url : "";
    $("pageInfo").textContent = currentURL
      ? "当前页：" + currentURL + "（未填写目标网址时自动作为起点）"
      : "当前标签页无可用 http(s) 网址，可在服务端指定 start_url";
  } catch (_) {
    $("pageInfo").textContent = "无法读取当前标签页，请在指令中说明目标网页";
  }
}

function authHeaders() {
  return { Authorization: "Bearer " + $("token").value.trim() };
}

async function api(path, options) {
  const init = Object.assign({}, options || {});
  init.headers = Object.assign({ "Content-Type": "application/json" }, authHeaders(), init.headers || {});
  const resp = await fetch(BASE + path, init);
  if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
  return resp.json();
}

function closeSource() {
  if (source) { source.close(); source = null; }
}

function subscribe(taskID, token) {
  closeSource();
  const url = BASE + "/tasks/" + encodeURIComponent(taskID) + "/events?token=" + encodeURIComponent(token);
  source = new EventSource(url);
  ["step", "snapshot", "result", "error"].forEach((type) => {
    source.addEventListener(type, (e) => {
      let evt;
      try { evt = JSON.parse(e.data); } catch (_) { evt = { message: e.data }; }
      const text = evt.message || evt.result || "";
      log("[" + type + (evt.step_seq ? " #" + evt.step_seq : "") + "] " + text,
        type === "error" ? "error" : (type === "result" ? "result" : ""));
      if (type === "result" || type === "error") {
        closeSource();
        $("stop").disabled = true;
        setStatus(type === "result" ? "已完成" : "执行失败");
        refreshHistory();
      }
    });
  });
  source.onerror = () => {
    if (source && source.readyState === EventSource.CLOSED) {
      log("SSE 已结束（可能缓冲过期，可在历史任务中查看 trace）", "meta");
      setStatus("流已结束");
    } else {
      setStatus("SSE 重连中");
      log("SSE 断开，正在按 Last-Event-ID 自动续传", "meta");
    }
  };
}

async function showTrace(taskID) {
  const data = await api("/tasks/" + encodeURIComponent(taskID) + "/trace");
  const steps = data.steps || [];
  log("--- trace " + taskID + "（" + steps.length + " 步）---", "meta");
  steps.forEach((s) => {
    log("#" + s.step_seq + " [" + s.phase + "] " + (s.decision || s.error || "") +
      " model=" + (s.model || "-") + " route=" + (s.route || "-") +
      " tokens=" + (s.tokens_in + s.tokens_out) + " cost=¥" + s.cost_cny);
  });
}

async function refreshHistory() {
  try {
    const data = await api("/tasks?limit=20");
    const box = $("history");
    box.textContent = "";
    (data.tasks || []).forEach((t) => {
      const row = document.createElement("div");
      row.className = "hist-item";
      const id = document.createElement("span");
      id.className = "hist-id";
      id.textContent = (t.instruction || t.task_id).slice(0, 34);
      const st = document.createElement("span");
      st.className = "hist-status";
      st.textContent = t.status;
      row.append(id, st);
      row.addEventListener("click", () => {
        showTrace(t.task_id).catch((err) => log("trace 读取失败: " + err.message, "error"));
      });
      box.appendChild(row);
    });
    if (!box.childElementCount) box.textContent = "暂无历史任务";
  } catch (err) {
    $("history").textContent = "历史读取失败: " + err.message;
  }
}

$("start").addEventListener("click", async () => {
  const token = $("token").value.trim();
  const instruction = $("instruction").value.trim();
  if (!instruction) return log("请输入任务描述", "meta");
  await saveToken(token);
  $("log").textContent = "";
  $("stop").disabled = false;
  $("trace").disabled = true;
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
    $("trace").disabled = false;
    log("任务已创建: " + currentTask + (data.status === "already_running" ? "（已运行）" : ""), "meta");
    subscribe(currentTask, token);
    refreshHistory();
  } catch (err) {
    closeSource();
    $("stop").disabled = true;
    setStatus("请求失败");
    log("请求失败: " + err.message, "error");
  }
});

$("stop").addEventListener("click", async () => {
  if (!currentTask) return;
  try {
    await api("/tasks/" + encodeURIComponent(currentTask) + "/cancel", { method: "POST" });
    log("已发送取消请求", "meta");
  } catch (err) {
    log("取消失败: " + err.message, "error");
  }
  closeSource();
  $("stop").disabled = true;
  setStatus("已停止");
  refreshHistory();
});

$("trace").addEventListener("click", () => {
  if (!currentTask) return;
  showTrace(currentTask).catch((err) => log("trace 读取失败: " + err.message, "error"));
});

loadToken();
detectPage();
refreshHistory();
