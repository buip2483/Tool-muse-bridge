package relay_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"musestudio-bridge/internal/relay"
)

func TestAdminContentCopyEditAndRestore(t *testing.T) {
	cfg := relay.Config{DataDir: t.TempDir(), AdminPassword: "separate-admin-password", AdminAccounts: []string{"MUSE_01", "MUSE_05"}}
	open := func() http.Handler {
		t.Helper()
		srv, err := relay.NewServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return srv.Handler()
	}
	h := open()
	get := func(path string) *httptest.ResponseRecorder {
		return adminRequest(h, "GET", path, "admin", cfg.AdminPassword)
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/admin/content", strings.NewReader(form.Encode()))
		req.SetBasicAuth("admin", cfg.AdminPassword)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	expect := func(w *httptest.ResponseRecorder, code int, texts ...string) {
		t.Helper()
		if w.Code != code {
			t.Fatalf("expected HTTP %d, got %d: %.300s", code, w.Code, w.Body.String())
		}
		for _, text := range texts {
			if !strings.Contains(w.Body.String(), text) {
				t.Fatalf("missing %q in response", text)
			}
		}
	}
	readCSRF := func() string {
		t.Helper()
		w := get("/admin/content")
		expect(w, 200, "Quản lý Prompt", "video_weekly_limit")
		m := regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`).FindStringSubmatch(w.Body.String())
		if len(m) != 2 {
			t.Fatal("CSRF token missing")
		}
		return m[1]
	}
	for _, path := range []string{"/admin/content", "/admin/copy?account=MUSE_01&format=text", "/admin/clipboard.js", "/admin/ui.css"} {
		expect(adminRequest(h, "GET", path, "", ""), 401)
	}
	expect(get("/admin/"), 200, "Copy Skill", "account=MUSE_01", "account=MUSE_05", "/admin/content", `/admin/ui.css`)
	expect(get("/admin/ui.css"), 200, "color-scheme:dark")
	expect(get("/admin/clipboard.js"), 200, "showModal")
	expect(get("/admin/content"), 200, `data-edit-tab="skill-panel"`, `id="draft-preview"`, `<option value="MUSE_05">MUSE_05</option>`)
	expect(get("/admin/copy?account=MUSE_99"), 404)
	expect(get("/admin/copy?account=MUSE_01&format=text"), 200, "`MUSE_01`", "inputs/MUSE_01", "outputs/MUSE_01", "video_weekly_limit", "attempt_id")

	csrf := readCSRF()
	form := url.Values{"action": {"save"}, "revision": {"0"}, "prompt": {"Chào {{ACCOUNT_ID}}"},
		"skill":        {"Dùng {{INPUT_FOLDER}} và {{OUTPUT_FOLDER}}. </textarea><script>never()</script>"},
		"input_folder": {"Inputs/{{ACCOUNT_ID}}"}, "output_folder": {"MuseStudio_Outputs"}}
	expect(post(form), 403)
	form.Set("csrf", csrf)
	expect(post(form), 303)
	expect(post(form), 409)
	w := get("/admin/copy?account=MUSE_05&format=text")
	expect(w, 200, "Chào MUSE_05", "Inputs/MUSE_05 và MuseStudio_Outputs")
	if w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("expected noncacheable plain text")
	}
	w = get("/admin/copy?account=MUSE_05")
	expect(w, 200, "&lt;/textarea&gt;", "Copy Prompt + Skill")
	if strings.Contains(w.Body.String(), "<script>never()") {
		t.Fatal("stored Skill not escaped")
	}

	h = open()
	expect(get("/admin/copy?account=MUSE_01&format=text"), 200, "Chào MUSE_01", "Inputs/MUSE_01 và MuseStudio_Outputs")
	w = get("/admin/content")
	expect(w, 200, `name="revision" value="1"`)
	m := regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`).FindStringSubmatch(w.Body.String())
	if len(m) != 2 || m[1] == csrf {
		t.Fatal("CSRF token not renewed after restart")
	}
	expect(post(url.Values{"action": {"restore"}, "revision": {"1"}, "csrf": {m[1]}}), 303)
	expect(get("/admin/copy?account=MUSE_05&format=text"), 200, "outputs/MUSE_05", "video_weekly_limit")
}
