package agentapi

import (
	"fmt"
	"html"
	"net/http"
	"os"
)

// downloadPage is what a person opens in the TV's own browser to get the app: plain HTML with no
// script and no outside files (built-in TV browsers are often very basic), large text, and one big
// link. It is served by this server itself, so it works by IP and port with nothing else running.
func (s *Server) downloadPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/d" && r.URL.Path != "/d/" {
		http.NotFound(w, r)
		return
	}
	file := `<a class="btn" href="/d/tv-patcher.apk">Download TV Patcher</a>`
	if _, err := os.Stat(s.AgentAPK); s.AgentAPK == "" || err != nil {
		file = `<p class="bad">This server has no TV app built in yet. Try again after it has been updated.</p>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>TV Patcher</title>
<style>
body{margin:0;padding:48px;background:#10151c;color:#f1f3f4;font:28px/1.5 sans-serif}
h1{font-size:46px;margin:0 0 8px}
p,li{max-width:900px}
li{margin:14px 0}
.btn{display:inline-block;margin:24px 0;padding:22px 40px;background:#4c8dff;color:#fff;border-radius:14px;font-size:36px;text-decoration:none;font-weight:bold}
.btn:focus{outline:6px solid #fff}
.muted{color:#9aa0a6}
.bad{color:#f28b82}
code{background:#1f2933;padding:2px 10px;border-radius:6px}
</style></head><body>
<h1>TV Patcher</h1>
<p class="muted">Keeps your patched apps up to date.</p>
%s
<ol>
<li>Choose <b>Download</b> above. When it finishes, open the file (from the browser's downloads or the notification).</li>
<li>If Android says it cannot install apps from this source, choose <b>Settings</b>, switch <b>Allow from this source</b> on, go back, and choose <b>Install</b>.</li>
<li>Open <b>TV Patcher</b> and follow the three steps. It finds this server by itself; if it asks for the address, it is <code>http://%s</code></li>
</ol>
</body></html>
`, file, html.EscapeString(r.Host))
}
