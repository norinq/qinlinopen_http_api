"use strict";
// 按页面元素的 ID 查找控件，供各视图和事件处理器共用。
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
  session_read_only: "请联系管理员更新会话，或改用可写的会话目录并重启服务。",
  upstream_error: "亲邻服务暂时不可用，请稍后重试。",
  open_in_progress: "已有开门请求正在处理。",
  door_not_found: "门禁已变更，请刷新列表。",
};
let sessionView = "";
let readOnly = false;
let selectedDoor = null;
let busy = false, doors = [], resendAt = 0;
let resendTimer;
const fields = document.querySelectorAll("button,input,select");
// 以纯文本更新状态提示，并按是否出错切换样式。
function message(text, error = false) {
  $("message").textContent = text;
  $("message").className = error ? "error" : "";
}
// 调用网页接口，随请求携带当前标签页的视图标识，并在会话状态变化后更新它。
async function api(path, body) {
  const headers = {"X-Qinlin-Web":"1", "Content-Type":"application/json"};
  if (sessionView) headers["X-Qinlin-View"] = sessionView;
  const res = await fetch("/api/" + path, {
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
// 按截止时间计算剩余秒数，页面从后台恢复后无需补跑每一次计时。
function updateSend() {
  const seconds = Math.max(0, Math.ceil((resendAt - Date.now()) / 1000));
  $("send").disabled = busy || seconds > 0;
  $("send").textContent = seconds ? seconds + " 秒后重发" : "获取验证码";
  return seconds;
}
// 根据请求状态、短信倒计时和当前门禁选择更新控件的可用性。
function controls() {
  // 请求期间先禁用所有交互控件，再应用各按钮独有的限制。
  fields.forEach(el => el.disabled = busy);
  updateSend();
  $("doors").disabled = busy || !doors.length;
  $("open").disabled = busy || !selectedDoor || !doors.includes(selectedDoor);
}
// 切换页面区域并清空旧列表。检查状态和刷新列表时保留原选择，待响应后核对。
function view(id, title, hint) {
  for (const name of ["login","unlock","panel"]) $(name).hidden = name !== id;
  $("title").textContent = title;
  $("hint").textContent = hint;
  $("retry").hidden = true;
  if (id !== "panel" && id !== "checking") selectedDoor = null;
  doors = [];
  $("doors").replaceChildren();
}
// 默认选中第一扇门，刷新时优先保留原选择。
async function list() {
  view("panel","我的门禁","正在读取门禁列表…");
  const result = await api("doors");
  // 任一记录缺少有效的字符串编号时，拒绝显示整份列表。
  if (!Array.isArray(result.doors) || result.doors.some(d =>
    typeof d?.communityId !== "string" || !d.communityId ||
    typeof d.doorControlId !== "string" || !d.doorControlId
  )) throw new Error("upstream_error");
  doors = result.doors;
  // 按选项中的显示方式合并空白，确保重名判断与用户看到的文字一致。
  const clean = text => text.trim().replace(/\s+/g, " ");
  // 名称为空时使用对应编号作为显示文字。
  const displayName = (name, id) => clean(name || "") || clean(id);
  // 组合小区名与门禁名，作为重名检查的基础标签。
  const labels = doors.map(d =>
    displayName(d.communityName, d.communityId) + " · " + displayName(d.doorName, d.doorControlId)
  );
  const counts = new Map();
  for (const name of labels) counts.set(name, (counts.get(name) || 0) + 1);
  // 预留所有带编号的标签，避免某扇门的原名恰好与另一扇门加编号后的名称重合。
  const withIDs = doors.map((d, i) => labels[i] + "（" + clean(d.communityId) + " / " + clean(d.doorControlId) + "）");
  const reserved = new Set(withIDs);
  const previous = selectedDoor;
  // 刷新时用两个原始编号找回门禁，防止列表顺序变化后选错门。
  const retained = previous && doors.find(d =>
    d.communityId === previous.communityId && d.doorControlId === previous.doorControlId
  );
  selectedDoor = retained ?? doors[0] ?? null;
  const select = $("doors");
  // 重名时附加编号，若带编号的标签仍有冲突，则为全列表添加序号。
  labels.forEach((name, i) => {
    const label = counts.get(name) > 1 || reserved.has(name) ? withIDs[i] : name;
    const prefix = reserved.size < doors.length ? (i + 1) + ". " : "";
    select.add(new Option(prefix + label, String(i)));
  });
  select.value = selectedDoor ? String(doors.indexOf(selectedDoor)) : "";
  $("hint").textContent = !doors.length ? "当前账号暂无可用门禁。" :
    previous && !retained ? "原门禁已不在列表中，已选中第一项。" : "";
}
// 清除当前视图标识，根据服务端的只读状态显示登录表单或只读提示。
function signin() {
  sessionView = "";
  if (readOnly) {
    view("", "会话只读，无法重新登录", errors.session_read_only);
    $("retry").hidden = false;
    return;
  }
  view("login","手机号登录","使用亲邻账号绑定的手机号获取验证码。");
}
// 同步服务端会话和浏览器授权状态，选择登录、解锁或门禁面板。
async function status() {
  const previousView = sessionView;
  view("checking", "正在检查登录状态", "");
  const state = await api("status");
  readOnly = state.readOnly === true;
  $("logout").hidden = readOnly;
  if (!state.active) signin();
  else if (!state.authorized) view("unlock","验证访问权限","已有登录会话，请验证此浏览器的访问权限。");
  else {
    // 仅在同一登录实例内恢复选择，列表刷新时再按原始编号核对。
    if (!previousView || sessionView !== previousView) selectedDoor = null;
    await list();
  }
}
// 一次只执行一个页面操作，统一处理会话变化和请求失败，结束后恢复控件。
async function run(task) {
  if (busy) return;
  busy = true;
  controls();
  message("");
  try {
    await task();
  } catch (e) {
    if (e.message === "session_read_only") {
      view("", "会话只读", errors.session_read_only);
      $("retry").hidden = false;
    } else if (e.message === "session_expired") {
      signin();
      if (!readOnly) message("登录已过期，请重新登录。",true);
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
// 手机号通过表单校验后才允许申请验证码。
$("send").onclick = () => {
  if (!$("phone").reportValidity()) return;
  // 等待服务端确认受理，再提示用户查收短信并启动重发倒计时。
  run(async () => {
    message("正在发送验证码…");
    await api("sms",{phone:$("phone").value});
    message("验证码已申请，请查收短信。");
    resendAt = Date.now() + 60000;
    // 倒计时只更新发送按钮。
    clearInterval(resendTimer);
    resendTimer = setInterval(() => {
      if (!updateSend()) clearInterval(resendTimer);
    },1000);
  });
};
for (const name of ["unlock","login"]) {
  // 拦截登录和解锁表单的默认提交，避免导航导致当前页面状态丢失。
  $(name).onsubmit = event => {
    event.preventDefault();
    // 按表单类型提交验证码或令牌，验证成功后清空输入并加载门禁。
    run(async () => {
      message("正在验证…");
      await api(name, name === "login" ? {phone:$("phone").value,code:$("code").value} : {token:$("token").value.trim()});
      $(name).reset();
      message("");
      await list();
    });
  };
}
// 将选项索引映射回当前门禁记录。
$("doors").onchange = () => {
  selectedDoor = doors[$("doors").selectedIndex] ?? null;
  $("hint").textContent = "";
  message("");
  controls();
};
// 刷新门禁列表，并尝试保留当前选择。
$("refresh").onclick = () => run(list);
// 重新查询会话状态，不重放上一次失败的操作。
$("retry").onclick = () => run(status);
// 核对选项和门禁记录一致后直接开门。
$("open").onclick = () => {
  const option = $("doors").selectedOptions[0];
  if (!option || option.disabled || !selectedDoor || doors[Number(option.value)] !== selectedDoor) return;
  const {communityId,doorControlId} = selectedDoor;
  // 按点击时的原始编号开门一次。结果不明确时提示现场核实，避免重复提交。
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
// 退出会影响所有浏览器和 API 调用方，操作前需再次确认。
$("logout").onclick = () => {
  if (!confirm("退出后，本服务的所有浏览器和 API 都将失去当前会话。确认退出？")) return;
  // 服务端确认已清除共享会话后，再切换回登录界面。
  run(async () => {
    await api("logout",{});
    signin();
    message("已退出登录。");
  });
};
// 首次展示或从浏览器历史恢复页面时，重新核对会话和授权。
window.addEventListener("pageshow", () => run(status));
