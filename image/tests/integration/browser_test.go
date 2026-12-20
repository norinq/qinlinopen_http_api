//go:build browser

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDoorLabels 验证重名门禁可区分，点击后直接按原始编号发出一次模拟开门请求。
func TestDoorLabels(t *testing.T) {
	// 仅在浏览器内模拟门禁操作。
	const fixture = `
	const rows = [
	  {communityId:"42", communityName:"小 区", doorControlId:"4", doorName:"南门（42 / 1）"},
	  {communityId:"42", communityName:"小 区", doorControlId:"1", doorName:"南门"},
	  {communityId:"42", communityName:" 小\t 区 ", doorControlId:"2", doorName:"南门 "},
	  {communityId:"42", communityName:"小 区", doorControlId:"3", doorName:"北门"}
	];
	// 模拟成功响应，让异步 json 方法返回指定的测试数据。
	const response = data => ({ok:true, headers:new Headers(), json:async () => data});
	const opens = [];
	let prompts = 0;
	let viewID = "first";
	let offline = false;
	// 记录意外弹窗并取消操作。
	window.confirm = () => { prompts++; return false; };
	// 记录开门请求的原始编号，不访问真实服务。
	window.fetch = async (path, options) => {
	  if (path === "api/status") {
	    if (offline) throw new Error("offline");
	    const state = response({active:true,authorized:true});
	    state.headers.set("X-Qinlin-View", viewID);
	    return state;
	  }
	  if (path === "api/doors") return response({doors:rows});
	  if (path === "api/open" && options.method === "POST") {
	    opens.push(JSON.parse(options.body));
	    return response({opened:true});
	  }
	  throw new Error("Unexpected request");
	};
	// 逐项点击开门，请求未完成时再次点击不应重复发送。
	async function checkLabels(expectedOpens) {
	  const select = document.getElementById("doors");
	  const button = document.getElementById("open");
	  if (select.selectedIndex !== 0 || select.value !== "0" || button.disabled ||
	      opens.length !== expectedOpens || document.getElementById("hint").textContent.includes("请选择")) return "wrong default";
	  for (const i of rows.keys()) {
	    const before = opens.length;
	    if (i > 0) {
	      select.value = String(i);
	      select.dispatchEvent(new Event("change"));
	    }
	    button.click();
	    button.click();
	    await new Promise(resolve => setTimeout(resolve, 0));
	    if (prompts || opens.length !== before + 1 || opens[before].communityId !== rows[i].communityId ||
	        opens[before].doorControlId !== rows[i].doorControlId || button.disabled ||
	        !document.getElementById("message").textContent.includes("开门请求成功")) return "wrong open";
	  }
	  // 列表只应包含实际门禁。
	  return [...select.options].map(o => o.text).join("|");
	}
	// 页面显示后等待初次加载完成，再切换到编号显示相同的第二组数据。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  const first = await checkLabels(0);
	  await run(list);
	  if ($("doors").value !== "3" || opens.length !== 4) return;
	  // 模拟从浏览器历史恢复，列表顺序变化时仍应选中原来的北门。
	  [rows[1], rows[3]] = [rows[3], rows[1]];
	  window.dispatchEvent(new PageTransitionEvent("pageshow", {persisted:true}));
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("doors").value !== "1" || opens.length !== 4) return;
	  // 恢复时短暂断网，重试仍应选中北门，不能悄悄切回第一扇门。
	  offline = true;
	  await run(status);
	  if ($("retry").hidden || !$("open").disabled) return;
	  offline = false;
	  $("retry").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("doors").value !== "1" || opens.length !== 4) {
	    document.body.textContent = "selection lost after retry: " + $("doors").value;
	    return;
	  }
	  // 登录实例变化后，即使门禁编号相同也不沿用旧选择。
	  viewID = "second";
	  await run(status);
	  if ($("doors").value !== "0" || opens.length !== 4) return;
	  rows.splice(0, rows.length,
	    {communityId:"42", communityName:"小区", doorControlId:"A 1", doorName:"南门"},
	    {communityId:"42", communityName:"小区", doorControlId:"A  1", doorName:"南门"});
	  document.getElementById("refresh").click();
	  // 等刷新操作完成后，将两次检查结果一起写入页面供 Go 测试读取。
	  await new Promise(resolve => setTimeout(resolve, 0));
	  const second = await checkLabels(4);
	  rows.length = 0;
	  await run(list);
	  if ($("doors").options.length || !$("open").disabled || opens.length !== 6) return;
	  document.body.textContent = first + "|" + second;
	}, 0), {once:true});`
	dom := browserPage(t, "/", fixture)
	const want = "小 区 · 南门（42 / 1）（42 / 4）|小 区 · 南门（42 / 1）|小 区 · 南门（42 / 2）|小 区 · 北门|" +
		"1. 小区 · 南门（42 / A 1）|2. 小区 · 南门（42 / A 1）"
	if !strings.Contains(dom, want) {
		t.Fatalf("door labels and direct opening: %s", dom)
	}
}

// TestSessionSaveErrorPage 验证保存失败时提示原因，保留当前登录表单或门禁面板。
func TestSessionSaveErrorPage(t *testing.T) {
	const fixture = `
	let active = false;
	const response = data => ({ok:!data.error, headers:new Headers(), json:async () => data});
	// 模拟登录和退出真正保存时才失败。
	window.fetch = async path => {
	  if (path === "api/status") return response({active, authorized:active});
	  if (path === "api/doors") return response({doors:[{communityId:"1",doorControlId:"2"}]});
	  if (path === "api/login" || path === "api/logout") return response({error:"save_failed"});
	  throw new Error("Unexpected request");
	};
	window.confirm = () => true;
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  if ($("login").hidden) return;
	  $("phone").value = "13000000000";
	  $("code").value = "012345";
	  $("login").requestSubmit();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("login").hidden || $("code").value || $("phone").value !== "13000000000" ||
	      !$("message").textContent.includes("session.json") || !$("message").textContent.includes("重新获取验证码")) return;
	  active = true;
	  await run(status);
	  if ($("panel").hidden || $("logout").hidden || $("open").disabled) return;
	  $("logout").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if (!$("panel").hidden && !$("logout").disabled && !$("open").disabled &&
	      $("message").textContent.includes("session.json") && $("message").textContent.includes("仍处于登录状态")) {
	    document.body.textContent = "save failure checks passed";
	  }
	}, 0));`
	if dom := browserPage(t, "/", fixture); !strings.Contains(dom, "<body>save failure checks passed</body>") {
		t.Fatalf("unexpected save failure page: %s", dom)
	}
}

// TestSMSCountdown 模拟计时器在后台暂停，检查恢复后只更新重发按钮。
func TestSMSCountdown(t *testing.T) {
	const fixture = `
	let now = 100000, tick;
	// 固定时间并手动触发倒计时。
	Date.now = () => now;
	window.setInterval = callback => { tick = callback; return 1; };
	window.clearInterval = () => { tick = null; };
	// 模拟未登录状态和成功的短信申请。
	window.fetch = async path => ({ok:true, headers:new Headers(), json:async () =>
	  path === "api/status" ? {active:false} : true});
	// 短信受理后模拟两次延迟回调。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  $("phone").value = "13000000000";
	  $("send").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if (!$("send").disabled || !tick) return;
	  $("phone").disabled = true;
	  now += 45000;
	  tick();
	  if (!$("phone").disabled || $("send").textContent !== "15 秒后重发") return;
	  now += 16000;
	  tick();
	  if (!tick && !$("send").disabled && $("send").textContent === "获取验证码") {
	    document.body.textContent = "countdown passed";
	  }
	}, 0));`
	if dom := browserPage(t, "/", fixture); !strings.Contains(dom, "<body>countdown passed</body>") {
		t.Fatalf("unexpected countdown: %s", dom)
	}
}

// TestBrowserSession 让浏览器自行收发 Cookie，使用本地服务和模拟上游完成登录、查询门禁、模拟开门和退出。
func TestBrowserSession(t *testing.T) {
	const fixture = `
	// 等待页面的异步操作结束，保留浏览器原生的 fetch 和 Cookie 行为。
	async function ready() {
	  while (busy) await new Promise(resolve => setTimeout(resolve, 10));
	}
	// 首次状态查询结束后模拟表单操作，只确认退出登录。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  await ready();
	  if ($("login").hidden) return;
	  $("phone").value = "13000000000";
	  $("send").click();
	  await ready();
	  $("code").value = "012345";
	  $("login").requestSubmit();
	  await ready();
	  if ($("panel").hidden || $("open").disabled || !(await api("status")).authorized) return;
	  $("open").click();
	  await ready();
	  if (!$("message").textContent.includes("开门请求成功")) return;
	  window.confirm = text => text.startsWith("退出");
	  $("logout").click();
	  await ready();
	  if (!$("login").hidden && !(await api("status")).active) document.body.textContent = "session checks passed";
	}, 0));`
	for _, entry := range []string{"/", "/home/entry/", "/home/gate_123"} {
		t.Run("path"+entry, func(t *testing.T) {
			if dom := browserPage(t, entry, fixture); !strings.Contains(dom, "<body>session checks passed</body>") {
				t.Fatalf("unexpected session page: %s", dom)
			}
		})
	}
}

// browserPage 模拟代理剥离目录，无末尾斜杠时传递前缀。测试脚本与网页共用 CSP。
func browserPage(t *testing.T, entry, fixture string) string {
	t.Helper()
	changeWebWorkingDir(t, "../..")
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{DeviceID: "device"},
		loginTransport{&fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}})
	prefix := strings.TrimSuffix(entry, "/")
	proxy := http.StripPrefix(prefix, h)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if entry == prefix {
			r.Header.Set("X-Forwarded-Prefix", prefix)
		}
		switch r.URL.Path {
		case entry:
			r.URL.Path = "/"
			index := httptest.NewRecorder()
			h.ServeHTTP(index, r)
			w.Header().Set("Content-Type", index.Header().Get("Content-Type"))
			w.Header().Set("Content-Security-Policy", index.Header().Get("Content-Security-Policy"))
			io.WriteString(w, strings.Replace(index.Body.String(), "</body>", `<script src="assets/check.js"></script></body>`, 1))
		case prefix + "/assets/check.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, `if (getComputedStyle(document.body).display !== "grid") throw Error("missing CSS");`+fixture)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "google-chrome", "--headless", "--disable-background-networking",
		"--user-data-dir="+t.TempDir(), "--virtual-time-budget=1000", "--dump-dom", server.URL+entry)
	dom, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(dom)
}
