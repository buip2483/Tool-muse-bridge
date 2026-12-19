const filters = document.getElementById('account-filters');
if (filters) {
  const search = document.getElementById('account-search');
  const buttons = [...filters.querySelectorAll('[data-filter]')];
  const rows = [...document.querySelectorAll('tr[data-account]')];
  let active = 'all';
  filters.hidden = false;
  function refresh() {
    const term = search.value.trim().toLowerCase();
    let count = 0;
    for (const row of rows) {
      const match = active === 'all' || (active === 'limited' && row.dataset.quota === 'limited') ||
        (active === 'online' && row.dataset.connected === 'true') || (active === 'offline' && row.dataset.connected === 'false');
      row.hidden = !match || !row.dataset.account.toLowerCase().includes(term);
      if (!row.hidden) count++;
    }
    document.getElementById('visible-count').textContent = `${count}/${rows.length} tài khoản`;
    document.getElementById('filter-empty').hidden = count > 0 || rows.length === 0;
  }
  for (const button of buttons) button.addEventListener('click', () => {
    active = button.dataset.filter;
    for (const item of buttons) item.setAttribute('aria-pressed', String(item === button));
    refresh();
  });
  search.addEventListener('input', refresh);
}

const editor = document.getElementById('template-editor');
if (editor) {
  const tabs = document.getElementById('edit-tabs');
  const buttons = [...tabs.querySelectorAll('[data-edit-tab]')];
  const panels = [...editor.querySelectorAll('[data-edit-panel]')];
  function show(id) {
    for (const button of buttons) button.setAttribute('aria-pressed', String(button.dataset.editTab === id));
    for (const panel of panels) panel.hidden = panel.id !== id;
  }
  tabs.hidden = false;
  show('prompt-panel');
  for (const button of buttons) button.addEventListener('click', () => show(button.dataset.editTab));
  editor.addEventListener('invalid', (event) => {
    const panel = event.target.closest('[data-edit-panel]');
    if (panel) show(panel.id);
  }, true);
  editor.addEventListener('input', () => { document.getElementById('edit-state').textContent = 'Có thay đổi chưa lưu.'; });
  const controls = document.getElementById('preview-controls');
  const dialog = document.getElementById('draft-preview');
  if (controls && typeof dialog.showModal === 'function') {
    const account = document.getElementById('preview-account');
    const saved = document.getElementById('saved-preview');
    controls.hidden = false;
    account.addEventListener('change', () => {
      const url = new URL(saved.href);
      url.searchParams.set('account', account.value);
      saved.href = url.href;
    });
    document.getElementById('preview-open').addEventListener('click', () => {
      const id = account.value;
      const value = (name) => editor.elements.namedItem(name).value.trim().replace(/\r\n/g, '\n');
      const replacements = {
        ACCOUNT_ID: id,
        INPUT_FOLDER: value('input_folder').replaceAll('{{ACCOUNT_ID}}', () => id),
        OUTPUT_FOLDER: value('output_folder').replaceAll('{{ACCOUNT_ID}}', () => id),
      };
      const render = (text) => text.replace(/\{\{(ACCOUNT_ID|INPUT_FOLDER|OUTPUT_FOLDER)\}\}/g, (_, key) => replacements[key]);
      document.getElementById('draft-title').textContent = 'Xem trước: ' + id;
      document.getElementById('draft-text').value = (render(value('prompt')) + '\n\n' + render(value('skill'))).trim();
      dialog.querySelector('[data-dialog-status]').textContent = '';
      dialog.showModal();
    });
  }
}

document.addEventListener('click', async (event) => {
  const button = event.target.closest('[data-copy-target]');
  if (button) {
    const text = document.getElementById(button.dataset.copyTarget);
    const status = button.closest('dialog')?.querySelector('[data-dialog-status]') || document.getElementById('copy-status');
    try { await navigator.clipboard.writeText(text.value); status.textContent = 'Đã sao chép.'; }
    catch { text.focus(); text.select(); status.textContent = 'Nhấn Ctrl+C hoặc Cmd+C để sao chép.'; }
    return;
  }
  const link = event.target.closest('[data-copy-account]');
  if (!link || !navigator.clipboard || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  const status = document.getElementById('copy-status');
  try {
    const url = new URL(link.href);
    url.searchParams.set('format', 'text');
    const response = await fetch(url, {mode: 'same-origin'});
    if (!response.ok) throw Error('copy unavailable');
    await navigator.clipboard.writeText(await response.text());
    status.textContent = 'Đã sao chép Prompt + Skill cho ' + link.dataset.copyAccount + '.';
  } catch { location.assign(link.href); }
});
