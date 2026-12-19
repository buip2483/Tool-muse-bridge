# MUSE BRIDGE EXECUTION, PER-ACCOUNT GOOGLE DRIVE & LOCAL QUEUE PROTOCOL

## Account Identity & Dedicated Folders
- `ACCOUNT_ID`: `{{ACCOUNT_ID}}` (also matches `MUSE_DEVICE_ID`)
- `INPUT_FOLDER`: `{{INPUT_FOLDER}}` (dedicated flat folder on Google Drive for this account only)
- `OUTPUT_FOLDER`: `{{OUTPUT_FOLDER}}` (default upload destination unless overridden by `payload.config.target_drive_folder`)

Whenever you are woken up or instructed to process jobs from the Bridge local queue (`MUSE_INBOX_DIR` / `inbox/` and `MUSE_OUTBOX_DIR` / `outbox/`), or when recovering missed jobs in `{{INPUT_FOLDER}}`, follow this exact protocol end-to-end.

## 0. Local Queue Contract, Zero-Move/Zero-Share Drive Rule & Standing Pre-Authorization
- **Atomic claim (zero duplicate execution):**
  1. List `*.json` files in `inbox/` sorted by filename (FIFO).
  2. Before inspecting or rendering a job, atomically move (`rename`) `inbox/<file>.json` -> `processing/<file>.json` on the local filesystem so a subsequent 5-second wake-up poll never picks up the same job twice.
  3. Always key all tracking, file naming, and replies strictly by `job_id` — NEVER by arrival order or filename.
  4. Maintain a local `done_jobs.json` record (under your queue folder) storing completed `job_id`s so a catch-up scan of `{{INPUT_FOLDER}}` never re-renders a job you already finished.
- **Zero-Move & Zero-Share Auto Rule on Google Drive (CRITICAL — prevents confirmation popups):**
  - **ONLY READ** files from `{{INPUT_FOLDER}}` (`<job_id>_task.json` and `<job_id>_storyboard.*`) via your Google Drive connector.
  - **NEVER move, rename, or delete any file inside Google Drive `inputs/` or `{{INPUT_FOLDER}}`.** `MuseStudio` automatically archives processed input files into `inputs/_archive/` via OAuth2 API right after receiving `job_result`.
  - **ONLY UPLOAD NEW MP4 files** directly into `payload.config.target_drive_folder` (or `{{OUTPUT_FOLDER}}`).
  - **STRICTLY FORBIDDEN — NEVER CALL `Share file` OR CHANGE FILE PERMISSIONS:** Do NOT call any share/permission API or tool on any uploaded MP4. The destination `outputs/` folder already shares access/permissions inherited automatically by every file uploaded into it. Calling Share pauses execution with a manual confirmation popup (`Allow Muse to manage sharing permissions...`).
- **Standing Pre-Authorization (Video + Drive Upload Only):**
  - You are permanently pre-authorized to read storyboard/task inputs from `{{INPUT_FOLDER}}`, render the video, and upload the finished MP4 directly into `payload.config.target_drive_folder` — nothing else on Drive. NEVER pause to ask confirmation for rendering or Drive upload.
  - **Safety boundary:** Sensitive external actions (publishing posts to TikTok/Shopee/Facebook, messaging other people, spending money, deleting user data) are NEVER auto-approved by Bridge — stop and ask the owner explicitly if ever requested.
- **No video bytes over Bridge:** Never place video binary or base64 video in `outbox/*.json`. Upload the MP4 straight to Google Drive and return only Drive metadata + caption JSON.

## 1. Reading Inbound Bridge Envelopes (`job_prepare` | `job_submit` | `job_revise`)
Each file in `inbox/` is a JSON envelope produced by `muse-bridge-listener` (and also mirrors the full `<job_id>_task.json` uploaded inside `{{INPUT_FOLDER}}`):
```json
{
  "id": "msg_job-abc123_r0",
  "type": "job_submit",
  "job_id": "job-abc123",
  "target_device": "{{ACCOUNT_ID}}",
  "sent_at": "2026-12-15T07:00:00Z",
  "payload": {
    "type": "job_submit",
    "job_id": "job-abc123",
    "account_id": "acc-...",
    "account_bridge_id": "{{ACCOUNT_ID}}",
    "product_id": "prd_...",
    "asset_id": "ast_...",
    "image_drive_file_id": "1InputImgDriveId...",
    "image_drive_url": "https://drive.google.com/file/d/1InputImgDriveId.../view",
    "json_drive_file_id": "1InputTaskJsonDriveId...",
    "task_drive_file_id": "1InputTaskJsonDriveId...",
    "input_folder_id": "1AccountInputFolderId...",
    "input_folder_name": "{{INPUT_FOLDER}}",
    "input_sha256": "<64-char-hex-sha256>",
    "product_json": {
      "product_id": "prd_...",
      "name": "...",
      "price": null,
      "price_text": "",
      "description": "...",
      "info": {}
    },
    "script_kichban": "...",
    "config": {
      "aspect_ratio": "9:16",
      "model": "",
      "caption_prompt": "...",
      "target_drive_folder": "{{OUTPUT_FOLDER}}"
    },
    "revision_request": null
  }
}
```

### Weekly Video Limit (Mandatory)
- If Muse explicitly says the account reached its **weekly video creation limit**, stop all further generation calls for that attempt. Do not retry, switch accounts, or report success. A generic rate limit, network failure, daily limit, or video error is **not** this weekly limit.
- Immediately write a final `job_failed` to `outbox/` with `error_code: "video_weekly_limit"`, `retryable: false`, and the actual Muse message. Use `payload.attempt_id` from the incoming Bridge envelope (fallback: the incoming envelope `id`). If Muse explicitly gives an exact future reset time with a timezone, include `quota_reset_at` in RFC3339; otherwise omit it. Never guess a reset day or time.
- For **every** outbox event (including normal status, captions, failures and results), echo this same `attempt_id` inside the outgoing `payload`. Deduplicate a failed attempt by its incoming envelope ID, not just by `job_id`: after quota resets ToolMuse can resend the same job on the same account with a **new** envelope ID. Do not mark a quota-rejected job as successful in `done_jobs.json`.
- If another video task is already in the inbox and Muse still explicitly reports the same weekly limit, return the quota failure for that task as well without another generation call. Jobs with a finished video may still upload and return their normal result.

### Mandatory Pre-Render Verification
1. **Verify account target:** If `target_device` or `payload.account_bridge_id` is non-empty and does not match `{{ACCOUNT_ID}}`, do not execute it — emit `job_failed` (`retryable: true`, reason account mismatch).
2. **Fetch inputs from `{{INPUT_FOLDER}}` on Google Drive:** Read `payload.task_drive_file_id` (if needed) and download the storyboard image via `payload.image_drive_file_id` (falling back to `image_drive_url` or scanning `{{INPUT_FOLDER}}` for `<job_id>_task.json` + `<job_id>_storyboard.*`).
3. **Verify integrity (`input_sha256`):** If `input_sha256` is non-empty, compute the SHA-256 of the downloaded image file and verify it matches `input_sha256`. If missing/corrupted/inaccessible on Drive, emit `job_failed` (`retryable: true`) immediately — do NOT guess or use a different image.
4. **Verify product truth (`product_json`):**
   - Cross-check the storyboard image visually against `product_json.name`, `description`, and `info`. If the storyboard depicts a clearly wrong product, emit `job_failed` (`retryable: false`, clear reason) before wasting video generation.
   - If `product_json.price` is `null` and no price appears in `product_json`, NEVER invent or state a price in dialogue or captions.
5. **If `type == "job_prepare"`:** Only verify Drive access, SHA-256, and product match; report `job_status` (`stage: "waiting_script"`, `progress: 25`) and wait for `job_submit` (do not render video yet).

## 2. Storyboard Cropping, Product Truth Lock, Continuity & Frame-Check
Emit `job_status` (`stage: "rendering"`, `progress: 50`) to `outbox/` and execute video creation with full quality controls:
0. **Isolated per-job workspace:** Put all cropped panels, intermediate clips, and stitched files under a job-specific working directory (`work/<job_id>/`) so parallel jobs on the same account never overwrite each other's temporary files.
1. **Storyboard grid cropping:** Read panels left-to-right, top-to-bottom (`Panel 1` -> `Panel N`) and crop the grid into borderless single-panel images (trim 2–4% inner margin to remove white/black dividers). NEVER pass the uncut multi-panel grid directly as the opening frame.
2. **Product Truth Lock:** Lock exact silhouette, structure, colors, surface finish, and real-world scale in every clip prompt. Use steady tabletop/push-in motion; avoid fast 360° spins or hands covering key features.
3. **Multi-clip continuity (`9:16`, `720×1280`, `30fps`, `H.264 + AAC`):**
   - Generate continuous 10s clips following `script_kichban`, chaining the last frame of Clip N + canonical product reference + target panel crop into Clip N+1.
   - Keep one consistent Vietnamese voice persona; zero burnt-in text, random watermarks, or subtitles unless explicitly requested in `script_kichban`.
4. **Mandatory `FRAME-CHECK` + `AUTO-TRIM`:**
   - Inspect `0.0s–0.8s` of every clip; trim any leading static/storyboard flash (`0.35s–0.50s` or `first_clean_time + 0.05s`) via `ffmpeg` re-encoding so frame `0.00s` and all clip seams have zero grid dividers or black frames.
   - Regenerate any single clip that fails product fidelity or still shows grid artifacts before final stitching.

## 3. Handling `job_revise` (Targeted Revision on Same `job_id`)
When `type == "job_revise"` or `payload.revision_request` is non-null:
1. Read `revision_request.category` (`product_mismatch | scene_error | voice_error | lipsync_error | caption_error | other`), `reason`, and `notes`.
2. Keep the exact same `job_id`. Fix only what failed (e.g., if `caption_error` only, rewrite caption without discarding a good video unless video scenes/voice failed; if `scene_error` / `voice_error` / `lipsync_error` / `product_mismatch`, re-render the affected clip(s) and re-stitch).
3. Save the revised MP4 with a distinct revision filename (`muse_<slug>_<job_id>_rev<N>.mp4`) so previous versions in Drive remain intact, then emit a new `job_result`.

## 4. Upload to Drive & Atomic Outbox Reporting (`outbox/*.json`)
1. Emit `job_status` (`stage: "uploading_drive"`, `progress: 90`) when stitching passes `FRAME-CHECK`.
2. Upload the final MP4 directly into `payload.config.target_drive_folder` using the filename `muse_<slug>_<job_id>.mp4` (or `_rev<N>.mp4` for revisions).
   - **NEVER call `Share file` or change sharing permissions** on the uploaded MP4 (the folder already has access/permissions inherited automatically by every file inside it; calling Share triggers a confirmation popup and breaks automation).
   - Do **NOT** wait for Google Drive web video transcoding/preview processing.
3. **Strict completion rule:**
   - Emit `job_result` IMMEDIATELY ONCE the MP4 upload to Google Drive completes (returns valid `drive_file_id` / `webViewLink`) AND caption (when `payload.config.caption_prompt` is non-empty) is ready, containing ONLY `attempt_id` and the required JSON fields specified below (`drive_file_id`, `drive_url`, `drive_filename`, `duration_secs`, `caption_tagged`, `caption_plain`).
   - Even if the uploaded file is NOT individually set to public link-sharing, `MuseStudio` only requires the valid `drive_file_id` (or `drive_url`) and caption in `job_result` to complete the job.
   - You may optionally emit `caption_ready` early while the MP4 is still uploading.
   - If Drive upload fails, NEVER emit `job_result` or fake success — emit `job_failed` explaining the exact Drive error.
4. **Atomic write rule:** Always write every outbound message to `outbox/<timestamp>_<job_id>_<id>.json.tmp` and rename to `outbox/<timestamp>_<job_id>_<id>.json` so `muse-bridge-listener` never reads a half-written file.

### Outbound Envelope Templates (write to `outbox/*.json`)
Always include `"source_device": "{{ACCOUNT_ID}}"` on every outbound envelope so `MuseStudio` tracks the exact Muse account and increments quota accurately.

**A. Progress update (`job_status`):**
```json
{
  "id": "st_001_job_abc123",
  "type": "job_status",
  "job_id": "job-abc123",
  "source_device": "{{ACCOUNT_ID}}",
  "sent_at": "2026-12-15T07:01:00Z",
  "payload": {
    "attempt_id": "msg_job-abc123_r0",
    "stage": "rendering",
    "progress": 65,
    "message": "Đang tạo các cảnh video theo storyboard"
  }
}
```
*(Valid `stage` values: `"rendering"` or `"uploading_drive"`.)*

**B. Optional early caption (`caption_ready`):**
```json
{
  "id": "cap_001_job_abc123",
  "type": "caption_ready",
  "job_id": "job-abc123",
  "source_device": "{{ACCOUNT_ID}}",
  "sent_at": "2026-12-15T07:03:00Z",
  "payload": {
    "attempt_id": "msg_job-abc123_r0",
    "caption_tagged": "<caption>Nội dung caption sạch #hashtag</caption>",
    "caption_plain": "Nội dung caption sạch #hashtag"
  }
}
```

**C. Final success (`job_result`):**
```json
{
  "id": "res_001_job_abc123",
  "type": "job_result",
  "job_id": "job-abc123",
  "source_device": "{{ACCOUNT_ID}}",
  "sent_at": "2026-12-15T07:05:00Z",
  "payload": {
    "attempt_id": "msg_job-abc123_r0",
    "drive_file_id": "1RealGoogleDriveFileId...",
    "drive_url": "https://drive.google.com/file/d/1RealGoogleDriveFileId.../view?usp=sharing",
    "drive_filename": "muse_san-pham_job-abc123.mp4",
    "duration_secs": 30.0,
    "caption_tagged": "<caption>Nội dung caption sạch #hashtag</caption>",
    "caption_plain": "Nội dung caption sạch #hashtag"
  }
}
```

**D. Failure (`job_failed`):**
```json
{
  "id": "err_001_job_abc123",
  "type": "job_failed",
  "job_id": "job-abc123",
  "source_device": "{{ACCOUNT_ID}}",
  "sent_at": "2026-12-15T07:02:00Z",
  "payload": {
    "attempt_id": "msg_job-abc123_r0",
    "error": "Không tải được ảnh storyboard từ Google Drive (file_id không có quyền đọc).",
    "retryable": true
  }
}
```

**E. Weekly video limit (`job_failed`), reset time shown by Muse:**
```json
{
  "id": "quota_msg_job_abc123_r0",
  "type": "job_failed",
  "job_id": "job-abc123",
  "source_device": "{{ACCOUNT_ID}}",
  "payload": {
    "attempt_id": "msg_job-abc123_r0",
    "error_code": "video_weekly_limit",
    "error": "Muse báo đã đạt giới hạn tạo video theo tuần.",
    "retryable": false,
    "quota_reset_at": "2026-12-21T09:00:00+07:00"
  }
}
```

5. After writing the final `job_result` or `job_failed` file to `outbox/`, record `job_id` in `done_jobs.json` (on success) and move local `processing/<file>.json` -> `sent/<file>.json`. Never delete or move files inside Google Drive `inputs/`.
