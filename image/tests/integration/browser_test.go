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
	const response = data => ({ok:true, json:async () => data});
	const opens = [];
	let prompts = 0;
	let active = true;
	let offline = false;
	// 记录意外弹窗并取消操作。
	window.confirm = () => { prompts++; return false; };
	// 记录开门请求的原始编号，不访问真实服务。
	window.fetch = async (path, options) => {
	  if (path === "api/status") {
	    if (offline) throw new Error("offline");
	    return response({active,authorized:active});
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
	  if ($("retry").hidden || !$("open").disabled || !$("message").textContent.includes("网络连接")) return;
	  offline = false;
	  $("retry").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("doors").value !== "1" || opens.length !== 4) {
	    document.body.textContent = "selection lost after retry: " + $("doors").value;
	    return;
	  }
	  // 切换到未登录状态时清除原选择。
	  active = false;
	  await run(status);
	  if ($("login").hidden || !$("open").disabled) return;
	  active = true;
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

// 等待页面完成异步请求和控件更新，再检查表单或面板。
const browserReadyJS = `
	async function ready() {
	  while (busy) await new Promise(resolve => setTimeout(resolve, 10));
	}
`

// TestSessionSaveErrorPage 验证保存失败时提示原因，保留当前登录表单或门禁面板。
func TestSessionSaveErrorPage(t *testing.T) {
	const fixture = browserReadyJS + `
	let active = false;
	const response = data => ({ok:!data.error, json:async () => data});
	let proxyBody;
	// 模拟登录和退出真正保存时才失败。
	window.fetch = async path => {
	  if (path === "api/status") return response({active, authorized:active});
	  if (path === "api/doors") return response({doors:[{communityId:"1",doorControlId:"2"}]});
	  if (path === "api/login" || path === "api/logout") {
	    if (proxyBody !== undefined) {
	      // 模拟代理延迟返回，确保断言不能依赖下一轮事件循环。
	      await new Promise(resolve => setTimeout(resolve, 20));
	      return new Response(proxyBody, {status:500});
	    }
	    return response({error:"save_failed"});
	  }
	  throw new Error("Unexpected request");
	};
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  await ready();
	  if ($("login").hidden) return;
	  $("phone").value = "13000000000";
	  $("code").value = "012345";
	  $("login").requestSubmit();
	  await ready();
	  if ($("login").hidden || $("code").value || $("phone").value !== "13000000000" ||
	      !$("message").textContent.includes("session.json") || !$("message").textContent.includes("重新获取验证码")) return;
	  for (proxyBody of ["<html>Server Error</html>", "", "{}", JSON.stringify({error:"Internal Server Error"})]) {
	    $("code").value = "012345";
	    $("login").requestSubmit();
	    await ready();
	    if ($("code").value || !$("message").textContent.includes("HTTP 500") ||
	        !$("message").textContent.includes("写入权限")) return;
	  }
	  proxyBody = undefined;
	  active = true;
	  await run(status);
	  if ($("panel").hidden || $("logout").hidden || $("open").disabled) return;
	  $("logout").click();
	  await ready();
	  if (!$("panel").hidden && !$("logout").disabled && !$("open").disabled &&
	      $("message").textContent.includes("session.json") && $("message").textContent.includes("仍处于登录状态")) {
	    document.body.textContent = "save failure checks passed";
	  }
	}, 0));`
	if dom := browserPage(t, "/", fixture); !strings.Contains(dom, "<body>save failure checks passed</body>") {
		t.Fatalf("unexpected save failure page: %s", dom)
	}
}

// TestSessionPageResponses 验证异常响应不会被当成操作成功，切换共享会话时清空旧表单。
func TestSessionPageResponses(t *testing.T) {
	const fixture = `
	let active = false;
	let rows = [];
	const response = data => ({ok:true, json:async () => data});
	window.fetch = async path => {
	  if (path === "api/status") return response({active});
	  if (path === "api/doors") return response({doors:rows});
	  if (path === "api/sms") return response(false);
	  if (path === "api/login") return response("true");
	  if (path === "api/logout") return response(null);
	  throw new Error("Unexpected request");
	};
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  $("phone").value = "13000000000";
	  $("code").value = "012345";
	  $("send").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("message").className !== "error") return;
	  $("login").requestSubmit();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("login").hidden || !$("code").value || $("message").className !== "error") return;
	  active = true;
	  await run(status);
	  if ($("panel").hidden || $("phone").value || $("code").value) return;
	  $("logout").click();
	  await new Promise(resolve => setTimeout(resolve, 0));
	  if ($("panel").hidden || $("message").className !== "error" ||
	      !$("hint").textContent.includes("暂无可用门禁")) return;
	  const door = {communityId:"42", doorControlId:"7"};
	  for (const invalid of [{communityId:" "}, {doorControlId:"\t"}, {doorName:{}}, {communityName:[]}]) {
	    rows = [door, {...door, ...invalid}];
	    await run(list);
	    if (!$("doors").disabled || $("doors").options.length || !$("open").disabled ||
	        !$("hint").textContent.includes("未能获取") || $("message").className !== "error") {
	      document.body.textContent = "invalid door accepted: " + JSON.stringify(invalid);
	      return;
	    }
	  }
	  rows = [door];
	  await run(list);
	  if ($("open").disabled || $("doors").options.length !== 1 || $("message").textContent) return;
	  active = "false";
	  await run(status);
	  if ($("panel").hidden && $("login").hidden && !$("retry").hidden && $("message").className === "error") {
	    document.body.textContent = "session responses passed";
	  }
	}, 0));`
	if dom := browserPage(t, "/", fixture); !strings.Contains(dom, "<body>session responses passed</body>") {
		t.Fatalf("unexpected session response handling: %s", dom)
	}
}

// TestSMSButton 验证短信请求结束后可立即重发，网关限流只显示错误提示。
func TestSMSButton(t *testing.T) {
	const fixture = `
	let sends = 0;
	window.fetch = async (path, options) => {
	  if (path === "api/status") return {ok:true, json:async () => ({active:false})};
	  if (path !== "api/sms" || options.method !== "POST" ||
	      JSON.parse(options.body).phone !== "13000000000") throw new Error("unexpected request");
	  sends++;
	  if (sends === 2) return {ok:false,json:async () => ({error:"wait"})};
	  return {ok:true,json:async () => true};
	};
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  $("phone").value = "13000000000";
	  for (const i of [1,2,3]) {
	    $("send").click();
	    await new Promise(resolve => setTimeout(resolve, 0));
	    const expected = i === 2 ? "发送过于频繁" : "验证码已申请";
	    if (sends !== i || $("send").disabled || $("send").textContent !== "获取验证码" ||
	        !$("message").textContent.includes(expected)) return;
	  }
	  document.body.textContent = "SMS button passed";
	}, 0));`
	if dom := browserPage(t, "/", fixture); !strings.Contains(dom, "<body>SMS button passed</body>") {
		t.Fatalf("unexpected SMS button state: %s", dom)
	}
}

// TestBrowserSession 使用浏览器原生请求和模拟上游完成直接登录、查询门禁、模拟开门和退出。
func TestBrowserSession(t *testing.T) {
	const fixture = browserReadyJS + `
	// 首次状态查询后直接提交已有验证码，登录流程不应申请短信或弹出确认框。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  await ready();
	  if ($("login").hidden) return;
	  $("phone").value = "13000000000";
	  $("code").value = "012345";
	  $("login").requestSubmit();
	  await ready();
	  if ($("panel").hidden || $("open").disabled || !(await api("status")).authorized) return;
	  $("open").click();
	  await ready();
	  if (!$("message").textContent.includes("开门请求成功")) return;
	  // 模拟代理重定向开门请求，浏览器不应向新地址重新提交。
	  const nativeFetch = window.fetch;
	  window.fetch = (path, options) => nativeFetch(path === "api/open" ? "api/redirect" : path, options);
	  $("open").click();
	  await ready();
	  window.fetch = nativeFetch;
	  if (!$("message").textContent.includes("无法确认开门结果")) return;
	  window.confirm = () => { throw new Error("unexpected confirmation"); };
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
		if r.URL.Path == prefix+"/api/sms" || r.Header.Get("X-Qinlin-Web") != "" || r.Header.Get("X-Qinlin-View") != "" || len(r.Cookies()) != 0 {
			t.Errorf("unexpected SMS request or browser credentials for %s", r.URL.Path)
		}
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
		case prefix + "/api/redirect":
			http.Redirect(w, r, prefix+"/api/replayed", http.StatusTemporaryRedirect)
		case prefix + "/api/replayed":
			t.Error("browser replayed the redirected request")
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
