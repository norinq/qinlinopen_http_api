"use strict";
// 按页面元素的 ID 查找控件，供各视图和事件处理器共用。
const $ = id => document.getElementById(id);
const errors = {
  busy: "服务正在处理其他请求，请稍后再试。",
  invalid_input: "请检查输入内容后重试。",
  invalid_phone: "请输入正确的 11 位手机号。",
  sms_config: "登录配置异常，请联系管理员。",
  sms_failed: "短信发送失败，请稍后再试。",
  wait: "发送过于频繁，请稍后再试。",
  invalid_code: "请输入 4 至 8 位数字验证码。",
  login_failed: "登录失败，请核对验证码或稍后再试。",
  save_failed: "无法保存 session.json，请检查文件和所在目录的写入权限，并查看服务日志。",
  session_server_error: "服务器返回 HTTP 500，请查看服务日志并检查 session.json 和所在目录的写入权限。",
  network_error: "请求失败，请检查网络连接。",
  invalid_response: "服务器响应异常，请查看服务日志。",
  upstream_error: "亲邻服务暂时不可用，请稍后重试。",
  open_in_progress: "已有开门请求正在处理。",
  door_not_found: "门禁已变更，请刷新列表。",
};
let selectedDoor = null;
let busy = false, doors = [];
const fields = document.querySelectorAll("button,input,select");
// 以纯文本更新状态提示，并按是否出错切换样式。
function message(text, error = false) {
  $("message").textContent = text;
  $("message").className = error ? "error" : "";
}
// 不跟随 API 重定向，避免浏览器把开门等请求重新提交到新地址。
async function api(path, body) {
  const res = await fetch("api/" + path, {
    method: body ? "POST" : "GET", cache: "no-store", redirect: "error",
    headers: body ? {"Content-Type":"application/json"} : {},
    body: JSON.stringify(body)
  }).catch(() => { throw new Error("network_error"); });
  // 反向代理可能用 HTML 或空正文替换错误响应，此时仍可按 HTTP 状态提示。
  const data = await res.json().catch(() => undefined);
  if (!res.ok) {
    const code = data?.error;
    if (typeof code === "string" && (Object.hasOwn(errors, code) ||
        ["session_expired","unauthorized","already_active"].includes(code))) throw new Error(code);
    if (res.status === 500 && (path === "login" || path === "logout")) throw new Error("session_server_error");
    throw new Error("invalid_response");
  }
  if (data === undefined) throw new Error("invalid_response");
  if (["sms","login","logout"].includes(path) && data !== true) throw new Error("upstream_error");
  if (path === "status" && typeof data?.active !== "boolean") throw new Error("upstream_error");
  return data;
}
// 请求结束后恢复控件，按当前列表更新门禁选择和开门按钮。
function controls() {
  // 请求期间先禁用所有交互控件，再应用各按钮独有的限制。
  fields.forEach(el => el.disabled = busy);
  $("doors").disabled = busy || !doors.length;
  $("open").disabled = busy || !selectedDoor || !doors.includes(selectedDoor);
}
// 切换页面区域并清空旧列表。检查状态和刷新列表时保留原选择，待响应后核对。
function view(id, title, hint) {
  for (const name of ["login","panel"]) $(name).hidden = name !== id;
  $("title").textContent = title;
  $("hint").textContent = hint;
  $("retry").hidden = true;
  if (id !== "panel" && id !== "checking") selectedDoor = null;
  doors = [];
  $("doors").replaceChildren();
}
// 默认选中第一扇门，刷新时优先保留原选择。
async function list() {
  $("login").reset();
  view("panel","我的门禁","正在读取门禁列表…");
  try {
    renderDoors(await api("doors"));
  } catch (e) {
    $("hint").textContent = "未能获取门禁列表。";
    throw e;
  }
}
function renderDoors(result) {
  // 更新列表前校验整批数据，编号只在判空时去除空白。
  if (!Array.isArray(result?.doors) || result.doors.some(d =>
    typeof d?.communityId !== "string" || !d.communityId.trim() ||
    typeof d.doorControlId !== "string" || !d.doorControlId.trim() ||
    (d.communityName != null && typeof d.communityName !== "string") ||
    (d.doorName != null && typeof d.doorName !== "string")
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
// 显示登录表单。
function signin() {
  view("login","手机号登录","输入亲邻账号的手机号和验证码。已有验证码可直接登录。");
}
// 同步服务端会话，选择登录或门禁面板。
async function status() {
  view("checking", "正在检查登录状态", "");
  const state = await api("status");
  if (!state.active) signin();
  else await list();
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
    if (e.message === "session_expired") {
      signin();
      message("登录已过期，请重新登录。",true);
    } else if (e.message === "session_server_error") {
      if (!$("login").hidden) $("code").value = "";
      message(errors.session_server_error + ($("login").hidden ? "请刷新页面确认登录状态。" : "修复后请重新获取验证码。"),true);
    } else if (e.message === "save_failed") {
      if (!$("login").hidden) $("code").value = "";
      message(errors.save_failed + ($("login").hidden ? "当前仍处于登录状态。" : "修复后请重新获取验证码。"),true);
    } else if (["unauthorized","already_active"].includes(e.message)) {
      $("login").reset();
      view("", "登录状态已变化", "请重新加载页面。");
      $("retry").hidden = false;
    } else {
      $("retry").hidden = !$("login").hidden || !$("panel").hidden;
      message(errors[e.message] || errors.invalid_response,true);
    }
  } finally {
    busy = false;
    controls();
  }
}
// 手机号通过表单校验后才允许申请验证码。
$("send").onclick = () => {
  if (!$("phone").reportValidity()) return;
  // 等待网关确认受理，再提示用户查收短信。
  run(async () => {
    message("正在发送验证码…");
    await api("sms",{phone:$("phone").value});
    message("验证码已申请，请查收短信。");
  });
};
$("login").onsubmit = event => {
  event.preventDefault();
  run(async () => {
    message("正在验证…");
    await api("login",{phone:$("phone").value,code:$("code").value});
    message("");
    await list();
  });
};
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
      if (["open_in_progress","door_not_found","session_expired","unauthorized"].includes(e.message)) throw e;
      message("无法确认开门结果，请先核实门状态，勿重复提交。",true);
    }
  });
};
$("logout").onclick = () => {
  // 服务端确认已清除共享会话后，再切换回登录界面。
  run(async () => {
    await api("logout",{});
    signin();
    message("已退出登录。");
  });
};
// 首次展示或从浏览器历史恢复页面时，重新核对会话。
window.addEventListener("pageshow", () => run(status));
