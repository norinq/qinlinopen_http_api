"use strict";
const $ = id => document.getElementById(id);
const errors = {
  busy: "服务正在处理其他请求，请稍后再试。",
  invalid_input: "请检查输入内容后重试。",
  invalid_phone: "请输入正确的 11 位手机号。",
  sms_config: "尚未配置短信服务，请联系管理员。",
  sms_failed: "短信发送失败，请稍后再试。",
  wait: "发送过于频繁，请稍后再试。",
  invalid_code: "请在申请短信的浏览器中验证，超时或多次失败请重新获取。",
  login_failed: "登录失败，请核对验证码或稍后再试。",
  invalid_token: "令牌无效或会话已过期，请刷新页面。",
  save_failed: "会话保存失败，请检查服务目录的写入权限。",
  upstream_error: "亲邻服务暂时不可用，请稍后重试。",
  open_in_progress: "已有开门请求正在处理。",
  door_not_found: "门禁已变更，请刷新列表。",
};
let sessionView = "";
let selectedDoor = null;
let busy = false, doors = [], countdown = 0;
function message(text, error = false) {
  $("message").textContent = text;
  $("message").className = error ? "error" : "";
}
async function api(path, body) {
  const headers = {"X-Qinlin-Web":"1", "Content-Type":"application/json"};
  if (sessionView) headers["X-Qinlin-View"] = sessionView;
  const res = await fetch("/web/" + path, {
    method: body ? "POST" : "GET", cache: "no-store",
    headers,
    body: JSON.stringify(body)
  });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error);
  if (["status","login","unlock","logout"].includes(path)) {
    sessionView = res.headers.get("X-Qinlin-View") || "";
  }
  return data;
}
function controls() {
  document.querySelectorAll("button,input,select").forEach(el => el.disabled = busy);
  $("send").disabled = busy || countdown > 0;
  $("send").textContent = countdown ? countdown + " 秒后重发" : "获取验证码";
  $("doors").disabled = busy || !doors.length;
  $("open").disabled = busy || !selectedDoor || !doors.includes(selectedDoor);
}
function view(id, title, hint) {
  for (const name of ["login","unlock","panel"]) $(name).hidden = name !== id;
  $("title").textContent = title;
  $("hint").textContent = hint;
  $("retry").hidden = true;
  if (id !== "panel") selectedDoor = null;
  doors = [];
  $("doors").replaceChildren();
}
async function list() {
  const initial = $("panel").hidden;
  view("panel","我的门禁","正在读取门禁列表…");
  const result = await api("doors");
  if (!Array.isArray(result.doors) || result.doors.some(d =>
    typeof d?.communityId !== "string" || !d.communityId ||
    typeof d.doorControlId !== "string" || !d.doorControlId
  )) throw new Error("upstream_error");
  doors = result.doors;
  // Count duplicates using the same whitespace users see in the option and confirmation.
  const clean = text => text.trim().replace(/\s+/g, " ");
  const displayName = (name, id) => clean(name || "") || clean(id);
  const labels = doors.map(d =>
    displayName(d.communityName, d.communityId) + " · " + displayName(d.doorName, d.doorControlId)
  );
  const counts = new Map();
  for (const name of labels) counts.set(name, (counts.get(name) || 0) + 1);
  // A door's own name can already contain another door's ID suffix.
  const withIDs = doors.map((d, i) => labels[i] + "（" + clean(d.communityId) + " / " + clean(d.doorControlId) + "）");
  const reserved = new Set(withIDs);
  const previous = selectedDoor;
  selectedDoor = previous ? doors.find(d =>
    d.communityId === previous.communityId && d.doorControlId === previous.doorControlId
  ) : (initial && doors.length === 1 ? doors[0] : null);
  const select = $("doors");
  if (!selectedDoor && doors.length) {
    const placeholder = new Option("请选择门禁", "");
    placeholder.disabled = true;
    select.add(placeholder);
  }
  labels.forEach((name, i) => {
    const label = counts.get(name) > 1 || reserved.has(name) ? withIDs[i] : name;
    const prefix = reserved.size < doors.length ? (i + 1) + ". " : "";
    select.add(new Option(prefix + label, String(i)));
  });
  select.value = selectedDoor ? String(doors.indexOf(selectedDoor)) : "";
  $("hint").textContent = !doors.length ? "当前账号暂无可用门禁。" :
    previous && !selectedDoor ? "原门禁已不在列表中，请重新选择。" : "请选择要打开的门禁。";
}
function signin() {
  sessionView = "";
  view("login","手机号登录","使用亲邻账号绑定的手机号获取验证码。");
}
async function status() {
  view("", "正在检查登录状态", "");
  const state = await api("status");
  if (!state.active) signin();
  else if (!state.authorized) view("unlock","验证访问权限","已有登录会话，请验证此浏览器的访问权限。");
  else await list();
}
async function run(task) {
  if (busy) return;
  busy = true;
  controls();
  message("");
  try {
    await task();
  } catch (e) {
    if (e.message === "session_expired") {
      signin();
      message("登录已过期，请重新登录。",true);
    } else if (["unauthorized","already_active","session_changed"].includes(e.message)) {
      view("", "登录状态已变化", "请重新加载页面。");
      $("retry").hidden = false;
    } else {
      if (!$("panel").hidden && !doors.length) $("hint").textContent = "未能获取门禁列表。";
      $("retry").hidden = !$("login").hidden || !$("panel").hidden;
      message(errors[e.message] || "请求失败，请检查网络连接。",true);
    }
  } finally {
    busy = false;
    controls();
  }
}
$("send").onclick = () => {
  if (!$("phone").reportValidity()) return;
  run(async () => {
    message("正在发送验证码…");
    await api("sms",{phone:$("phone").value});
    message("验证码已申请，请查收短信。");
    countdown = 60;
    const timer = setInterval(() => {
      if (--countdown === 0) clearInterval(timer);
      controls();
    },1000);
  });
};
for (const name of ["unlock","login"]) {
  $(name).onsubmit = event => {
    event.preventDefault();
    run(async () => {
      message("正在验证…");
      await api(name, name === "login" ? {phone:$("phone").value,code:$("code").value} : {token:$("token").value.trim()});
      $(name).reset();
      message("");
      await list();
    });
  };
}
$("doors").onchange = () => {
  const value = $("doors").value;
  selectedDoor = value === "" ? null : doors[Number(value)];
  $("hint").textContent = "请选择要打开的门禁。";
  message("");
  controls();
};
$("refresh").onclick = () => run(list);
$("retry").onclick = () => run(status);
$("open").onclick = () => {
  const option = $("doors").selectedOptions[0];
  if (!option || option.disabled || !selectedDoor || doors[Number(option.value)] !== selectedDoor) return;
  if (!confirm("确认打开「" + option.text + "」？")) return;
  const {communityId,doorControlId} = selectedDoor;
  run(async () => {
    message("正在发送开门请求…");
    try {
      const result = await api("open",{communityId,doorControlId});
      if (result.opened !== true) throw new Error();
      message("开门请求成功，请现场确认门已打开。");
    } catch (e) {
      if (["open_in_progress","door_not_found","session_expired","unauthorized","session_changed"].includes(e.message)) throw e;
      message("无法确认开门结果，请先核实门状态，勿重复提交。",true);
    }
  });
};
$("logout").onclick = () => {
  if (!confirm("退出后，本服务的所有浏览器和 API 都将失去当前会话。确认退出？")) return;
  run(async () => {
    await api("logout",{});
    signin();
    message("已退出登录。");
  });
};
window.addEventListener("pageshow", () => run(status));
