package relay

import (
	"bytes"
	"embed"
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

//go:embed adminui/*
var adminUI embed.FS

var contentPage = template.Must(template.New("content.html").ParseFS(adminUI, "adminui/content.html", "adminui/shared.html"))
var copyPage = template.Must(template.New("copy.html").ParseFS(adminUI, "adminui/copy.html", "adminui/shared.html"))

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
		Accounts        []adminAccountRow
	}{s.currentAdminContent(), s.adminCSRF, r.URL.Query().Get("saved") == "1", s.cfg.DataDir == "", s.adminAccountRows(time.Now().UTC())})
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

func (s *Server) handleAdminClipboard(w http.ResponseWriter, r *http.Request) {
	s.serveAdminAsset(w, r, "adminui/ui.js", "text/javascript; charset=utf-8")
}

func (s *Server) handleAdminCSS(w http.ResponseWriter, r *http.Request) {
	s.serveAdminAsset(w, r, "adminui/ui.css", "text/css; charset=utf-8")
}

func (s *Server) serveAdminAsset(w http.ResponseWriter, r *http.Request, filename, contentType string) {
	if !s.requireAdmin(w, r) || !adminMethod(w, r, "GET, HEAD") {
		return
	}
	body, err := adminUI.ReadFile(filename)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
