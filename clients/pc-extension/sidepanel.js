// AgentHarness PC side panel: talks to local Go server over HTTP + SSE.
const BASE = "http://127.0.0.1:8080";
let source = null;
let currentTask = null;

const log = (msg) => {
  const box = document.getElementById("log");
  box.textContent += msg + "\n";
  box.scrollTop = box.scrollHeight;
};

document.getElementById("start").addEventListener("click", async () => {
  const token = document.getElementById("token").value;
  const instruction = document.getElementById("instruction").value.trim();
  if (!instruction) return log("请输入任务描述");
  document.getElementById("log").textContent = "";
  document.getElementById("stop").disabled = false;
  try {
    const resp = await fetch(BASE + "/tasks", {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: "Bearer " + token },
      body: JSON.stringify({ session_id: "pc-sidepanel", instruction }),
    });
    if (!resp.ok) throw new Error("HTTP " + resp.status + " " + (await resp.text()));
    const data = await resp.json();
    currentTask = data.task_id;
    log("任务已创建: " + currentTask);
    source = new EventSource(BASE + "/tasks/" + currentTask + "/events?token=" + encodeURIComponent(token));
    ["step", "snapshot", "result", "error"].forEach((type) => {
      source.addEventListener(type, (e) => {
        const evt = JSON.parse(e.data);
        log("[" + type + "] " + (evt.message || evt.result || ""));
      });
    });
    source.onerror = () => {
      log("SSE 断开，正在自动重连（Last-Event-ID 续传）");
    };
  } catch (err) {
    log("请求失败: " + err.message);
    document.getElementById("stop").disabled = true;
  }
});

document.getElementById("stop").addEventListener("click", async () => {
  if (!currentTask) return;
  const token = document.getElementById("token").value;
  await fetch(BASE + "/tasks/" + currentTask + "/cancel", {
    method: "POST",
    headers: { Authorization: "Bearer " + token },
  });
  if (source) source.close();
  log("已发送取消请求");
  document.getElementById("stop").disabled = true;
});
