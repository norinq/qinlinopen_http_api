//go:build browser

package integration

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"qinlinopen_http_api/internal/qinlin"
)

// TestDoorLabels 验证重名、编号后缀冲突和空白差异下的选项可区分，且确认框与选项文字一致。
func TestDoorLabels(t *testing.T) {
	// Load the embedded page with synthetic data and cancel every confirmation.
	const fixture = `<script>
	const rows = [
	  {communityId:"42", communityName:"小 区", doorControlId:"4", doorName:"南门（42 / 1）"},
	  {communityId:"42", communityName:"小 区", doorControlId:"1", doorName:"南门"},
	  {communityId:"42", communityName:" 小\t 区 ", doorControlId:"2", doorName:"南门 "},
	  {communityId:"42", communityName:"小 区", doorControlId:"3", doorName:"北门"}
	];
	// 模拟成功响应，让异步 json 方法返回指定的测试数据。
	const response = data => ({ok:true, headers:new Headers(), json:async () => data});
	// 只响应状态和门禁查询，其他请求均视为测试异常。
	window.fetch = async path => {
	  if (path === "/web/status") return response({active:true,authorized:true});
	  if (path === "/web/doors") return response({doors:rows});
	  throw new Error("Unexpected request");
	};
	// 逐项触发开门确认并核对提示文字，返回全部选项的显示文本。
	function checkLabels() {
	  const select = document.getElementById("doors");
	  const prompts = [];
	  // 记录实际提示并取消确认，确保测试不会提交开门指令。
	  window.confirm = text => { prompts.push(text); return false; };
	  for (const i of rows.keys()) {
	    select.value = String(i);
	    select.dispatchEvent(new Event("change"));
	    document.getElementById("open").click();
	    if (prompts[i] !== "确认打开「" + select.selectedOptions[0].text + "」？") return "wrong confirmation";
	  }
	  // 按页面顺序提取选项文字，保留占位项供断言检查。
	  return [...select.options].map(o => o.text).join("|");
	}
	// 页面显示后等待初次加载完成，再切换到编号显示相同的第二组数据。
	window.addEventListener("pageshow", () => setTimeout(() => {
	  const first = checkLabels();
	  rows.splice(0, rows.length,
	    {communityId:"42", communityName:"小区", doorControlId:"A 1", doorName:"南门"},
	    {communityId:"42", communityName:"小区", doorControlId:"A  1", doorName:"南门"});
	  document.getElementById("refresh").click();
	  // 等刷新操作完成后，将两次检查结果一起写入页面供 Go 测试读取。
	  setTimeout(() => { document.body.textContent = first + "|" + checkLabels(); }, 0);
	}, 0));
	</script>`
	dom := browserPage(t, fixture)
	const want = "请选择门禁|小 区 · 南门（42 / 1）（42 / 4）|小 区 · 南门（42 / 1）|小 区 · 南门（42 / 2）|小 区 · 北门|" +
		"请选择门禁|1. 小区 · 南门（42 / A 1）|2. 小区 · 南门（42 / A 1）"
	if !strings.Contains(dom, want) {
		t.Fatalf("door labels and confirmations: %s", dom)
	}
}

// TestReadOnlyPage 验证只读页面隐藏登录和退出入口，保留解锁和开门功能，并能切回可写登录页面。
func TestReadOnlyPage(t *testing.T) {
	const fixture = `<script>
	let state = {readOnly:true,active:false,authorized:false};
	// 模拟成功响应，让异步 json 方法返回当前测试状态或门禁数据。
	const response = data => ({ok:true, headers:new Headers(), json:async () => data});
	// 为页面提供可切换的授权状态和一扇模拟门禁。
	window.fetch = async path => {
	  if (path === "/web/status") return response(state);
	  if (path === "/web/doors") return response({doors:[{communityId:"1",doorControlId:"2"}]});
	  throw new Error("Unexpected request");
	};
	// 等首次状态查询结束，再依次模拟未授权、已授权和恢复可写的页面状态。
	window.addEventListener("pageshow", () => setTimeout(async () => {
	  // 按元素 ID 读取对应控件的隐藏状态。
	  const hidden = id => document.getElementById(id).hidden;
	  if (!hidden("login") || hidden("retry") || !document.getElementById("title").textContent.includes("只读")) return;
	  state.active = true;
	  await run(status);
	  if (hidden("unlock")) return;
	  state.authorized = true;
	  await run(status);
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

// browserPage 在本地提供注入测试脚本的内嵌页面，用无头浏览器执行后返回页面 DOM。
func browserPage(t *testing.T, fixture string) string {
	t.Helper()
	h := qinlin.NewWeb("", qinlin.Session{}, nil, nil)
	page := strings.Replace(call(h, "GET", "/", "").Body.String(), "</body>", fixture+"</body>", 1)
	mux := http.NewServeMux()
	mux.Handle("/assets/", h)
	// 仅在测试入口注入模拟脚本，静态资源仍由原网页处理器提供。
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "google-chrome", "--headless", "--disable-background-networking",
		"--user-data-dir="+t.TempDir(), "--virtual-time-budget=1000", "--dump-dom", server.URL)
	dom, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(dom)
}
