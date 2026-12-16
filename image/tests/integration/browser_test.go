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

func TestDoorLabels(t *testing.T) {
	// Load the embedded page with synthetic data and cancel every confirmation.
	const fixture = `<script>
	const rows = [
	  {communityId:"42", communityName:"小 区", doorControlId:"4", doorName:"南门（42 / 1）"},
	  {communityId:"42", communityName:"小 区", doorControlId:"1", doorName:"南门"},
	  {communityId:"42", communityName:" 小\t 区 ", doorControlId:"2", doorName:"南门 "},
	  {communityId:"42", communityName:"小 区", doorControlId:"3", doorName:"北门"}
	];
	const response = data => ({ok:true, headers:new Headers(), json:async () => data});
	window.fetch = async path => {
	  if (path === "/web/status") return response({active:true,authorized:true});
	  if (path === "/web/doors") return response({doors:rows});
	  throw new Error("Unexpected request");
	};
	function checkLabels() {
	  const select = document.getElementById("doors");
	  const prompts = [];
	  window.confirm = text => { prompts.push(text); return false; };
	  for (const i of rows.keys()) {
	    select.value = String(i);
	    select.dispatchEvent(new Event("change"));
	    document.getElementById("open").click();
	    if (prompts[i] !== "确认打开「" + select.selectedOptions[0].text + "」？") return "wrong confirmation";
	  }
	  return [...select.options].map(o => o.text).join("|");
	}
	window.addEventListener("pageshow", () => setTimeout(() => {
	  const first = checkLabels();
	  rows.splice(0, rows.length,
	    {communityId:"42", communityName:"小区", doorControlId:"A 1", doorName:"南门"},
	    {communityId:"42", communityName:"小区", doorControlId:"A  1", doorName:"南门"});
	  document.getElementById("refresh").click();
	  setTimeout(() => { document.body.textContent = first + "|" + checkLabels(); }, 0);
	}, 0));
	</script>`
	h := qinlin.NewWeb("", qinlin.Session{}, nil, nil)
	page := strings.Replace(call(h, "GET", "/", "").Body.String(), "</body>", fixture+"</body>", 1)
	mux := http.NewServeMux()
	mux.Handle("/assets/", h)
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
	const want = "请选择门禁|小 区 · 南门（42 / 1）（42 / 4）|小 区 · 南门（42 / 1）|小 区 · 南门（42 / 2）|小 区 · 北门|" +
		"请选择门禁|1. 小区 · 南门（42 / A 1）|2. 小区 · 南门（42 / A 1）"
	if err != nil || !strings.Contains(string(dom), want) {
		t.Fatalf("door labels and confirmations: %v\n%s", err, dom)
	}
}
