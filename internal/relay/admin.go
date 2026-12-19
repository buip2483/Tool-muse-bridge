package relay

import (
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
)

type adminAccountRow struct {
	ID         string
	Online     bool
	Quota      string
	ResetAt    string
	ReportedAt string
}

var adminPage = template.Must(template.New("admin").Parse(`<!doctype html>
<html lang="vi">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Muse Bridge — Hạn mức video hằng tuần</title>
<style>
body{font:1rem/1.5 system-ui,sans-serif;margin:2rem auto;padding:0 1rem;max-width:64rem}
section{overflow:auto}table{width:100%;border-collapse:collapse}th,td{text-align:left;padding:.65rem;border-bottom:1px solid #aaa;vertical-align:top}
</style>
<script src="/admin/clipboard.js" defer></script>
</head>
<body>
<main>
<h1>Muse Bridge — Hạn mức video hằng tuần</h1>
<p>Hạn mức hiển thị theo báo cáo mới nhất từ mỗi thiết bị Muse, không phải kết quả kiểm tra trực tiếp hay quyết định lập lịch. Thời gian theo UTC.</p>
<p><a href="/admin/content">Quản lý Prompt &amp; Skill</a></p>
<p id="copy-status" role="status"></p>
<section aria-label="Tài khoản Muse">
<table>
<thead><tr><th scope="col">ID tài khoản</th><th scope="col">Kết nối</th><th scope="col">Hạn mức báo cáo</th><th scope="col">Thời điểm đặt lại</th><th scope="col">Nhận báo cáo lúc</th><th scope="col">Skill</th></tr></thead>
<tbody>
{{range .}}<tr><th scope="row">{{.ID}}</th><td>{{if .Online}}Trực tuyến{{else}}Ngoại tuyến{{end}}</td><td>{{.Quota}}</td><td>{{.ResetAt}}</td><td>{{.ReportedAt}}</td><td><a href="/admin/copy?account={{.ID}}" data-copy-account="{{.ID}}">Copy Skill</a></td></tr>
{{else}}<tr><td colspan="6">Chưa có tài khoản Muse được cấu hình, kết nối hoặc gửi báo cáo.</td></tr>{{end}}
</tbody>
</table>
</section>
</main>
</body>
</html>`))

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if strings.TrimSpace(s.cfg.AdminPassword) == "" {
		http.NotFound(w, r)
		return false
	}
	username, password, ok := r.BasicAuth()
	if !ok || username != "admin" || !tokenMatch(password, s.cfg.AdminPassword) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Muse Bridge Admin", charset="UTF-8"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func adminMethod(w http.ResponseWriter, r *http.Request, allow string) bool {
	for _, method := range strings.Split(allow, ", ") {
		if r.Method == method {
			return true
		}
	}
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) || !adminMethod(w, r, "GET, HEAD") {
		return
	}
	serveAdminTemplate(w, r, adminPage, s.adminAccountRows(time.Now().UTC()))
}

func (s *Server) adminAccountRows(now time.Time) []adminAccountRow {
	s.mu.Lock()
	online := s.onlineMuseDevicesLocked()
	s.mu.Unlock()
	reports := s.store.VideoQuotaReports()

	devices := make(map[string]bool, len(s.cfg.AdminAccounts)+len(online)+len(reports))
	for _, id := range s.cfg.AdminAccounts {
		if id = strings.TrimSpace(id); id != "" {
			devices[id] = false
		}
	}
	for id := range reports {
		devices[id] = false
	}
	for _, id := range online {
		devices[id] = true
	}

	rows := make([]adminAccountRow, 0, len(devices))
	for id, isOnline := range devices {
		row := adminAccountRow{ID: id, Online: isOnline, Quota: "Chưa có báo cáo hết hạn mức", ResetAt: "—", ReportedAt: "—"}
		if report, ok := reports[id]; ok {
			row.ReportedAt = report.ReportedAt.UTC().Format(time.RFC3339)
			switch {
			case report.ResetAt.IsZero():
				row.Quota = "Báo hết hạn mức — tạm giữ đến khi xác minh"
				row.ResetAt = "Chưa rõ"
			case !now.Before(report.ResetAt):
				row.Quota = "Đã qua thời điểm đặt lại báo cáo — chưa xác minh hạn mức"
				row.ResetAt = report.ResetAt.UTC().Format(time.RFC3339Nano)
			default:
				row.Quota = "Báo hết hạn mức — đang chờ đặt lại"
				row.ResetAt = report.ResetAt.UTC().Format(time.RFC3339Nano)
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}
