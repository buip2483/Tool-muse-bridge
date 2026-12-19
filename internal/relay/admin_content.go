package relay

import (
	"bytes"
	_ "embed"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"musestudio-bridge/internal/store"
)

//go:embed default_skill.md
var defaultSkill string

const defaultPrompt = "Hãy cập nhật hướng dẫn thường trực cho các job Muse Bridge theo Skill bên dưới. Bạn phụ trách {{ACCOUNT_ID}}. Thư mục mặc định: {{INPUT_FOLDER}} (đầu vào) và {{OUTPUT_FOLDER}} (đầu ra); ưu tiên ID thư mục được gửi trong từng job. Khi Muse báo hết hạn mức tạo video tuần, dừng tạo video và báo mã video_weekly_limit qua outbox theo Skill. Không đổi tài khoản, không gọi Share file. Đây chỉ là cập nhật hướng dẫn, không cài lại Listener hay đổi token."

func defaultAdminContent() store.AdminContent {
	return store.AdminContent{Prompt: defaultPrompt, Skill: defaultSkill,
		InputFolder: "inputs/{{ACCOUNT_ID}}", OutputFolder: "outputs/{{ACCOUNT_ID}}"}
}

func (s *Server) currentAdminContent() store.AdminContent {
	v := s.store.AdminContent()
	if v.Revision == 0 {
		return defaultAdminContent()
	}
	return v
}

func renderAdminContent(value store.AdminContent, id string) (string, string) {
	input := strings.ReplaceAll(value.InputFolder, "{{ACCOUNT_ID}}", id)
	output := strings.ReplaceAll(value.OutputFolder, "{{ACCOUNT_ID}}", id)
	r := strings.NewReplacer("{{ACCOUNT_ID}}", id, "{{INPUT_FOLDER}}", input, "{{OUTPUT_FOLDER}}", output)
	return r.Replace(value.Prompt), r.Replace(value.Skill)
}

var contentPage = template.Must(template.New("content").Parse(`<!doctype html>
<html lang="vi"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Quản lý Prompt & Skill</title><style>
body{font:1rem/1.55 system-ui,sans-serif;margin:2rem auto;padding:0 1rem;max-width:64rem;color:#19253a}label{display:block;font-weight:600;margin:1rem 0 .25rem}textarea,input:not([type=hidden]){box-sizing:border-box;width:100%;padding:.65rem;font:inherit}textarea{font-family:monospace}button{margin:.75rem .5rem 0 0;padding:.5rem .85rem;cursor:pointer}code{background:#eef2f9;padding:.1rem .3rem}.note{padding:.75rem;background:#eef2f9}
</style></head><body><main><a href="/admin/">← Tài khoản Muse</a><h1>Quản lý Prompt &amp; Skill</h1>
{{if .Saved}}<p role="status" class="note">Đã lưu. Các lượt Copy Skill mới sẽ dùng nội dung này.</p>{{end}}
{{if .Volatile}}<p role="status" class="note">Chưa cấu hình BRIDGE_DATA_DIR. Nội dung chỉ tồn tại đến khi Relay khởi động lại.</p>{{end}}
<p>Đây là mẫu chung của dashboard Bridge. Không tự gửi nội dung cho Muse và không sửa Skill trong ToolMuse. Không dán mật khẩu hoặc token vào đây.</p>
<p>Biến chèn: <code>{{"{{ACCOUNT_ID}}"}}</code>, <code>{{"{{INPUT_FOLDER}}"}}</code>, <code>{{"{{OUTPUT_FOLDER}}"}}</code>. ID thư mục do ToolMuse gửi trong từng job vẫn được ưu tiên.</p>
<form method="post" action="/admin/content">
<input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="revision" value="{{.Value.Revision}}">
<label for="prompt">Prompt mở đầu</label><textarea id="prompt" name="prompt" rows="5">{{.Value.Prompt}}</textarea>
<label for="skill">Skill thực thi</label><textarea id="skill" name="skill" rows="16" required>{{.Value.Skill}}</textarea>
<label for="input_folder">Mẫu thư mục đầu vào</label><input id="input_folder" name="input_folder" value="{{.Value.InputFolder}}" required>
<label for="output_folder">Mẫu thư mục đầu ra (có thể nhập tên thư mục chung)</label><input id="output_folder" name="output_folder" value="{{.Value.OutputFolder}}" required>
<button type="submit" name="action" value="save">Lưu Prompt &amp; Skill</button>
</form>
<details><summary>Khôi phục mẫu đi kèm Relay</summary><p>Thao tác này thay cả prompt, Skill và mẫu thư mục đang lưu.</p>
<form method="post" action="/admin/content"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="revision" value="{{.Value.Revision}}"><button type="submit" name="action" value="restore">Xác nhận khôi phục</button></form></details>
</main></body></html>`))

var copyPage = template.Must(template.New("copy").Parse(`<!doctype html>
<html lang="vi"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Copy Skill</title>
<style>body{font:1rem/1.55 system-ui,sans-serif;max-width:64rem;margin:2rem auto;padding:0 1rem}textarea{box-sizing:border-box;width:100%;padding:.75rem;font-family:monospace;margin-top:.75rem}button{padding:.5rem .8rem}</style><script src="/admin/clipboard.js" defer></script>
</head><body><main><a href="/admin/">← Tài khoản Muse</a><h1>Copy Skill: {{.ID}}</h1><p>Dán nội dung vào chat của đúng tài khoản Muse. Không cần cài lại Listener.</p>
<button type="button" data-copy-target="copy-text">Copy Prompt + Skill</button> <span id="copy-status" role="status"></span>
<textarea id="copy-text" aria-label="Prompt và Skill đã điền" rows="22" readonly>{{.Text}}</textarea>
</main></body></html>`))

func serveAdminTemplate(w http.ResponseWriter, r *http.Request, page *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	var body bytes.Buffer
	if err := page.Execute(&body, data); err != nil {
		log.Printf("admin template render error: %v", err)
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}
	_, _ = body.WriteTo(w)
}

func (s *Server) handleAdminContent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) || !adminMethod(w, r, "GET, HEAD, POST") {
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Không đọc được biểu mẫu hoặc nội dung quá lớn.", http.StatusBadRequest)
			return
		}
		if !tokenMatch(r.PostForm.Get("csrf"), s.adminCSRF) {
			http.Error(w, "Biểu mẫu hết hạn hoặc không hợp lệ; hãy tải lại trang.", http.StatusForbidden)
			return
		}
		revision, err := strconv.ParseUint(r.PostForm.Get("revision"), 10, 64)
		if err != nil {
			http.Error(w, "Phiên bản không hợp lệ.", http.StatusBadRequest)
			return
		}
		next := defaultAdminContent()
		next.Revision = revision
		switch r.PostForm.Get("action") {
		case "save":
			next.Prompt = strings.TrimSpace(r.PostForm.Get("prompt"))
			next.Skill = strings.TrimSpace(r.PostForm.Get("skill"))
			next.InputFolder = strings.TrimSpace(r.PostForm.Get("input_folder"))
			next.OutputFolder = strings.TrimSpace(r.PostForm.Get("output_folder"))
			if len(next.Prompt) > 16<<10 || len(next.Skill) > 96<<10 || next.Skill == "" || next.InputFolder == "" || next.OutputFolder == "" || len(next.InputFolder) > 512 || len(next.OutputFolder) > 512 {
				http.Error(w, "Skill và thư mục không được trống. Prompt tối đa 16 KiB, Skill 96 KiB; mỗi mẫu thư mục tối đa 512 byte.", http.StatusBadRequest)
				return
			}
		case "restore":
		default:
			http.Error(w, "Thao tác không hợp lệ.", http.StatusBadRequest)
			return
		}
		if err := s.store.SaveAdminContent(next); err != nil {
			if errors.Is(err, store.ErrAdminContentConflict) {
				http.Error(w, "Nội dung đã được sửa ở tab khác; hãy tải lại trước khi lưu.", http.StatusConflict)
				return
			}
			log.Printf("admin content save error: %v", err)
			http.Error(w, "Không lưu được nội dung.", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/admin/content?saved=1", http.StatusSeeOther)
		return
	}
	serveAdminTemplate(w, r, contentPage, struct {
		Value           store.AdminContent
		CSRF            string
		Saved, Volatile bool
	}{s.currentAdminContent(), s.adminCSRF, r.URL.Query().Get("saved") == "1", s.cfg.DataDir == ""})
}

func (s *Server) handleAdminCopy(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) || !adminMethod(w, r, "GET, HEAD") {
		return
	}
	id := r.URL.Query().Get("account")
	found := false
	for _, row := range s.adminAccountRows(time.Now().UTC()) {
		if row.ID == id {
			found = true
			break
		}
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	prompt, skill := renderAdminContent(s.currentAdminContent(), id)
	text := strings.TrimSpace(prompt + "\n\n" + skill)
	if r.URL.Query().Get("format") == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(text))
		}
		return
	}
	serveAdminTemplate(w, r, copyPage, struct{ ID, Text string }{id, text})
}

const clipboardJS = `document.addEventListener('click', async (event) => {
  const status = document.getElementById('copy-status');
  const button = event.target.closest('[data-copy-target]');
  if (button) {
    const text = document.getElementById(button.dataset.copyTarget);
    try { await navigator.clipboard.writeText(text.value); status.textContent = 'Đã sao chép.'; }
    catch { text.focus(); text.select(); status.textContent = 'Nhấn Ctrl+C hoặc Cmd+C để sao chép.'; }
    return;
  }
  const link = event.target.closest('[data-copy-account]');
  if (!link || !navigator.clipboard || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  try {
    const url = new URL(link.href);
    url.searchParams.set('format', 'text');
    const response = await fetch(url, {mode: 'same-origin'});
    if (!response.ok) throw Error('copy unavailable');
    await navigator.clipboard.writeText(await response.text());
    status.textContent = 'Đã sao chép Prompt + Skill cho ' + link.dataset.copyAccount + '.';
  } catch { location.assign(link.href); }
});`

func (s *Server) handleAdminClipboard(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) || !adminMethod(w, r, "GET, HEAD") {
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(clipboardJS))
	}
}
