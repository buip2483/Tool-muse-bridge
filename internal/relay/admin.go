package relay

import (
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
)

type adminAccountRow struct {
	ID          string
	Online      bool
	Quota       string
	ResetAt     string
	ReportedAt  string
	QuotaKind   string
	ResetISO    string
	ReportedISO string
}

var adminPage = template.Must(template.New("accounts.html").ParseFS(adminUI, "adminui/accounts.html", "adminui/shared.html"))

var vietnamTime = time.FixedZone("Vietnam", 7*60*60)

func adminDisplayTime(t time.Time) string {
	return t.In(vietnamTime).Format("15:04 · 02/01/2006")
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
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
	rows := s.adminAccountRows(time.Now().UTC())
	view := struct {
		Rows                     []adminAccountRow
		Online, Offline, Limited int
	}{Rows: rows}
	for _, row := range rows {
		if row.Online {
			view.Online++
		} else {
			view.Offline++
		}
		if row.QuotaKind == "limited" {
			view.Limited++
		}
	}
	serveAdminTemplate(w, r, adminPage, view)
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
			row.ReportedAt = adminDisplayTime(report.ReportedAt)
			row.ReportedISO = report.ReportedAt.UTC().Format(time.RFC3339)
			if !report.ResetAt.IsZero() {
				row.ResetISO = report.ResetAt.UTC().Format(time.RFC3339Nano)
				row.ResetAt = adminDisplayTime(report.ResetAt)
			}
			switch {
			case report.ResetAt.IsZero():
				row.QuotaKind = "limited"
				row.Quota = "Báo hết hạn mức — tạm giữ đến khi xác minh"
				row.ResetAt = "Chưa rõ"
			case !now.Before(report.ResetAt):
				row.QuotaKind = "past"
				row.Quota = "Đã qua thời điểm đặt lại báo cáo — chưa xác minh hạn mức"

			default:
				row.QuotaKind = "limited"
				row.Quota = "Báo hết hạn mức — đang chờ đặt lại"

			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}
