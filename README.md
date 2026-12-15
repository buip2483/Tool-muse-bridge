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
