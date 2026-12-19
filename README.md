# MuseStudio Bridge (Relay + Muse Listener)

Bridge gọn nhẹ viết hoàn toàn bằng Go chuẩn (không phụ thuộc thư viện ngoài), chỉ trung chuyển gói JSON nhẹ (`job_prepare`, `job_submit`, `job_revise`, `job_status`, `job_result`, `job_failed`, `ping/pong`, `ack`). Ảnh storyboard và video đi qua **Google Drive**.

## 1. Build toàn bộ binary (Linux amd64/arm64 + Windows amd64)

```powershell
cd MuseStudio\bridge
.\build.ps1
```

File đầu ra nằm trong `MuseStudio\bridge\dist\`:
- `muse-bridge-relay-*`: chạy trên Render, Container App, VPS Linux hoặc Windows.
- `muse-bridge-listener-*`: chạy trên máy Muse để nhận job vào hàng đợi local và đẩy phản hồi về.

## 2. Chạy Relay

### Trên Render (Docker)
- Deploy thư mục `MuseStudio/bridge` bằng `Dockerfile` hoặc `render.yaml`.
- Render tự cấp `PORT` và `wss://<app>.onrender.com`; đặt `BRIDGE_TOKEN` trong Environment Variables.

### Trên VPS / Container Linux / Windows
```bash
BRIDGE_TOKEN="secret-token" BRIDGE_DATA_DIR="./relay_data" ./muse-bridge-relay-linux-amd64 -listen :8080
```
Nếu chạy sau Tailscale hoặc mạng riêng thì giữ `-listen :8080`; nếu mở trực tiếp VPS có cert TLS thì truyền thêm `-tls-cert` và `-tls-key`.

## 3. Chạy Listener phía Muse (hoặc test cục bộ bằng `--mock-muse`)

### Test thử trọn bộ ngay trên máy Windows (không cần chờ Muse thật)
1. Mở terminal 1 chạy Relay cục bộ:
   ```powershell
   .\dist\muse-bridge-relay-windows-amd64.exe -listen 127.0.0.1:8080 -token dev-token -data-dir .\relay_data
   ```
2. Mở terminal 2 chạy Listener chế độ mô phỏng Muse:
   ```powershell
   .\dist\muse-bridge-listener-windows-amd64.exe -relay-url ws://127.0.0.1:8080 -token dev-token -queue-dir .\muse_queue -mock-muse
   ```
3. Vào **MuseStudio → AI Providers → Muse Bridge**, điền `ws://127.0.0.1:8080` và token `dev-token`, bật **Muse Bridge**, bấm **Lưu Bridge** rồi gửi job từ Board/Hàng đợi.

### Đo độ trễ đánh thức (Giai đoạn D — 20 lượt ping)
```powershell
.\dist\muse-bridge-listener-windows-amd64.exe -relay-url ws://127.0.0.1:8080 -token dev-token -benchmark-pings 20
```

## 4. Dashboard chỉ đọc: hạn mức video hằng tuần

- Đặt `BRIDGE_ADMIN_PASSWORD` thành mật khẩu mạnh, **khác** các token cầu nối; nếu để trống, dashboard bị tắt (404). Mở `https://<relay>/admin/` và đăng nhập HTTP Basic bằng tên `admin`. Chỉ dùng HTTPS khi triển khai (TLS trực tiếp hoặc qua reverse proxy tin cậy); không gửi mật khẩu qua HTTP công khai. Đặt token cầu nối để tránh cho thiết bị không được xác thực gửi báo cáo.
- `BRIDGE_ADMIN_ACCOUNTS` là danh sách tùy chọn, phân tách bằng dấu phẩy, ví dụ `MUSE_01,MUSE_02`. Dùng đúng `device_id` của listener: danh sách này cho phép hiển thị cả tài khoản chưa kết nối. Thiết bị đang kết nối hoặc từng báo hết hạn mức cũng tự xuất hiện. `BRIDGE_DATA_DIR` trên ổ đĩa/volume bền vững giữ báo cáo qua các lần khởi động lại; nếu không đặt, dữ liệu chỉ ở bộ nhớ.
- Muse gửi `job_failed` với `payload.error_code="video_weekly_limit"`, `payload.error` như thường lệ và có thể thêm `payload.quota_reset_at` (RFC 3339 có múi giờ, ví dụ `2026-12-21T07:00:00+07:00`). Để ToolMuse đối chiếu đúng lần chạy khi lập lịch, phản hồi cần đặt `payload.attempt_id` bằng `payload.attempt_id` của lệnh đến (hoặc `id` của envelope lệnh đến nếu thiếu). Dashboard chỉ ghi nhận báo cáo của thiết bị và không dùng `attempt_id`. Relay dùng `device_id` của kết nối Muse thay cho `source_device` tự khai trong envelope. Dashboard chỉ hiển thị ID, trạng thái kết nối, trạng thái báo cáo và thời điểm theo giờ Việt Nam (UTC+7); không hiển thị nội dung lỗi, dữ liệu job hay token.
- Không có báo cáo **không** có nghĩa là còn hạn mức. Nếu thiếu thời điểm reset hợp lệ, báo cáo hiển thị đang giữ đến khi được xác minh; nếu thời điểm đã qua, dashboard cũng không khẳng định hạn mức đã được làm mới. Trang web không kiểm tra hạn mức trực tiếp hay điều phối job.

### Copy Skill và quản lý nội dung

- Tại `/admin/`, bấm **Copy Skill** ở dòng tài khoản cần cập nhật. Bridge lấy Prompt + Skill đang lưu, điền `{{ACCOUNT_ID}}`, `{{INPUT_FOLDER}}`, `{{OUTPUT_FOLDER}}` rồi sao chép. Nếu trình duyệt không cấp quyền clipboard, trang xem trước cho phép sao chép thủ công.
- Mục **Quản lý Prompt & Skill** cho phép sửa prompt mở đầu, mẫu Skill và mẫu tên thư mục đầu vào/đầu ra, hoặc khôi phục mẫu đi kèm Relay. Nếu dùng đầu ra chung, nhập tên thư mục chung ở mẫu đầu ra (ví dụ `MuseStudio_Outputs`). ID thư mục trong job do ToolMuse gửi vẫn được ưu tiên.
- Bấm Lưu chỉ cập nhật lần sao chép tiếp theo trên dashboard; không tự gửi prompt vào chat Muse, không sửa Skill trong ToolMuse và không cần nhập token ở đây.
- Để giữ nội dung qua lần redeploy/restart, trỏ `BRIDGE_DATA_DIR` vào ổ đĩa bền vững. Không có ổ đĩa bền vững (ví dụ Render Free) thì nội dung lưu có thể mất sau restart/redeploy.
- Khi cập nhật Skill mặc định trong source, đồng bộ phần bắt đầu bằng `# MUSE BRIDGE EXECUTION` từ tài liệu Skill Bridge của MuseStudio sang `internal/relay/default_skill.md`. Các bản chỉnh sửa đã lưu không tự bị ghi đè khi Relay cập nhật.
