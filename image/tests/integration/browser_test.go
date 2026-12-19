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
	const fixture = `<script>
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
	}, 0), {once:true});
	</script>`
	dom := browserPage(t, fixture)
	const want = "小 区 · 南门（42 / 1）（42 / 4）|小 区 · 南门（42 / 1）|小 区 · 南门（42 / 2）|小 区 · 北门|" +
		"1. 小区 · 南门（42 / A 1）|2. 小区 · 南门（42 / A 1）"
	if !strings.Contains(dom, want) {
		t.Fatalf("door labels and direct opening: %s", dom)
	}
}

// TestReadOnlyPage 验证只读页面隐藏登录和退出入口，保留开门功能，并能切回可写登录页面。
func TestReadOnlyPage(t *testing.T) {
	const fixture = `<script>
	let state = {readOnly:true,active:false,authorized:false};
	// 模拟成功响应，让异步 json 方法返回当前测试状态或门禁数据。
	const response = data => ({ok:true, headers:new Headers(), json:async () => data});
	// 为页面提供可切换的授权状态和一扇模拟门禁。
	window.fetch = async path => {
	  if (path === "api/status") return response(state);
	  if (path === "api/doors") return response({doors:[{communityId:"1",doorControlId:"2"}]});
	  throw new Error("Unexpected request");
	};
	// 等首次状态查询结束，再依次模拟有效会话和恢复可写的页面状态。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  // 按元素 ID 读取对应控件的隐藏状态。
	  const hidden = id => document.getElementById(id).hidden;
	  if (!hidden("login") || hidden("retry") || !document.getElementById("title").textContent.includes("只读")) return;
	  state.active = true;
	  await run(status);
	  if (document.getElementById("unlock")) return;
	  if (hidden("panel") || !hidden("logout") || document.getElementById("open").disabled) return;
	  state = {readOnly:false,active:false,authorized:false};
	  await run(status);
	  if (!hidden("login")) document.body.textContent = "read-only checks passed";
	}, 0));
	</script>`
	if dom := browserPage(t, fixture); !strings.Contains(dom, "<body>read-only checks passed</body>") {
		t.Fatalf("unexpected read-only page: %s", dom)
	}
}

// TestSMSCountdown 模拟计时器在后台暂停，检查恢复后只更新重发按钮。
func TestSMSCountdown(t *testing.T) {
	const fixture = `<script>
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
	}, 0));
	</script>`
	if dom := browserPage(t, fixture); !strings.Contains(dom, "<body>countdown passed</body>") {
		t.Fatalf("unexpected countdown: %s", dom)
	}
}

// TestBrowserSession 让浏览器自行收发 Cookie，使用本地服务和模拟上游完成登录、查询门禁、模拟开门和退出。
func TestBrowserSession(t *testing.T) {
	const fixture = `<script>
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
	}, 0));
	</script>`
	for _, prefix := range []string{"", "/gate", "/home/entry"} {
		t.Run("path"+prefix, func(t *testing.T) {
			if dom := browserPageAt(t, fixture, prefix); !strings.Contains(dom, "<body>session checks passed</body>") {
				t.Fatalf("unexpected session page: %s", dom)
			}
		})
	}
}

// browserPage 在本地提供注入测试脚本的静态页面，用无头浏览器执行后返回页面 DOM。
func browserPage(t *testing.T, fixture string) string {
	t.Helper()
	return browserPageAt(t, fixture, "")
}

// browserPageAt 模拟代理只剥离入口前缀，不重写 Cookie 或网页内容。
func browserPageAt(t *testing.T, fixture, prefix string) string {
	t.Helper()
	t.Setenv("QINLIN_WEB_DIR", "../../src/web")
	// 每个浏览器测试独立保存会话，将所有上游调用交给模拟传输层。
	h := NewWeb(filepath.Join(t.TempDir(), "session.json"), Session{DeviceID: "device"},
		loginTransport{&fake{t: t, response: `{"code":0,"data":{"openDoorState":1}}`}})
	page := strings.Replace(call(h, "GET", "/", "").Body.String(), "</body>", fixture+"</body>", 1)
	mux := http.NewServeMux()
	mux.Handle("/assets/", h)
	mux.Handle("/api/", h)
	// 仅在测试入口注入模拟脚本，静态资源仍由原网页处理器提供。
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	})
	server := httptest.NewServer(http.StripPrefix(prefix, mux))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "google-chrome", "--headless", "--disable-background-networking",
		"--user-data-dir="+t.TempDir(), "--virtual-time-budget=1000", "--dump-dom", server.URL+prefix+"/")
	dom, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(dom)
}
